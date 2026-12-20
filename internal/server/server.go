package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog/log"
	"mcp_coder/internal/agent"
	"mcp_coder/internal/config"
	"mcp_coder/internal/logger"
	"mcp_coder/internal/memory"
	"mcp_coder/internal/tools"
	"mcp_coder/internal/tunnel"
	"mcp_coder/internal/ui"
	"mcp_coder/internal/version"
	"mcp_coder/internal/workspace"
)

// boolPtr returns a pointer to the given bool value (for ToolAnnotations pointer fields).
func boolPtr(b bool) *bool { return &b }

// Server represents the running MCP_CODER server.
type Server struct {
	cfg        *config.Config
	httpServer *http.Server
	// tunnelURL is the public URL, once the tunnel opened (publicURL);
	// publishing is set while it is still opening.
	publicMu   sync.Mutex
	tunnelURL  string
	publishing bool
	registry   *workspace.Registry

	// startedAt is when Start ran, so server_status can report an uptime.
	startedAt time.Time

	// chat is the conversation with the user; nil until Start opens its log.
	chat *chatHub
	// remote signs a phone in to the chat through the tunnel (TODO #336);
	// nil when its sessions file cannot be opened.
	remote *remoteChat
	// telegram is the Telegram bridge, agent the built-in agent and its
	// loop's context (telegram.go); nil when the config asks for none.
	telegram  *telegramBridge
	agent     *agent.Agent
	agentCtx  context.Context
	agentStop context.CancelFunc
	agentDone chan struct{}
	// mem is the agent's long-term memory (memory.go), opened on first use.
	memOnce sync.Once
	mem     *memory.Store
	// lan is the chat's LAN listener (TODO #1001); nil until watchLAN,
	// which Start calls before anything is served.
	lan *lanChat

	// results is the result shape taken up from an edited config file; nil
	// until the file changes it, and cfg.Results holds the start's.
	results atomic.Value

	// tunnel is the live tunnel: its child process, the tail of its output,
	// and the restart bookkeeping reported by /healthz and server_status.
	tunnel tunnelSupervisor

	// Restart pacing, overridden in tests so a restart can be observed without
	// waiting seconds for it. Zero means the defaults apply, and a restartLimit
	// of zero means keep restarting for as long as the server runs, which is
	// what production wants from a tunnel that is down.
	restartBase  time.Duration
	restartMax   time.Duration
	restartLimit int
	// openDelays are the pauses between tries to open the tunnel; nil is
	// openRetryDelays. A test sets short ones.
	openDelays []time.Duration

	// publish starts the tunnel and returns its URL; nil is startTunnel. A
	// test sets it to see whether Start publishes without running one.
	publish func() string

	// sweptJobs are the background jobs a run that ended without its
	// shutdown left running, stopped as this one started (TODO #351).
	sweptJobs []string
	// ledgerOwner is the pid of another server whose ledger the state
	// folder holds: this run keeps none of its own.
	ledgerOwner int
}

// New creates a new MCP_CODER server.
func New(cfg *config.Config) (*Server, error) {
	logger.Init(string(cfg.Logging.Level), string(cfg.Logging.Format))
	tools.SetShell(cfg.Shell)
	workspace.SetProtected(ownFiles(cfg))

	return &Server{
		cfg:      cfg,
		registry: workspace.NewRegistry(cfg),
	}, nil
}

// ownFiles lists what belongs to the server itself, which no file tool may
// read or change even inside a root (see workspace.Protected): the config
// folder (token, roots), the state folder (chat log, workspace ids), the tunnel
// credentials, and the executable with its tools folder, where a planted
// cloudflared would run on the next tunnel start.
func ownFiles(cfg *config.Config) []workspace.Protected {
	list := []workspace.Protected{
		{Path: cfg.ConfigDir, What: "configuration folder"},
		{Path: cfg.StateDir, What: "state folder"},
		{Path: cfg.CredentialsFile(), What: "tunnel credentials"},
		{Path: tunnel.ToolsDir(), What: "helper programs folder"},
	}
	if exe, err := os.Executable(); err == nil {
		list = append(list, workspace.Protected{Path: exe, What: "executable"})
	}
	return list
}

// Start begins listening for connections.
func (s *Server) Start() error {
	// Listening beyond this machine without a token puts a shell on the
	// network for anyone who reaches the port, as a tunnel without one would
	// put it on the internet (which openTunnel refuses for the same reason).
	if !isLoopbackHost(s.cfg.Host) && strings.TrimSpace(s.cfg.AuthToken) == "" {
		return fmt.Errorf("host %q listens beyond this machine and no auth token is set, so anyone who reaches the port could run commands here; "+
			"make a token with: mcp-coder config token new, or listen on 127.0.0.1 (mcp-coder config set host 127.0.0.1)", s.cfg.Host)
	}

	mux := http.NewServeMux()

	// Health check. It reports the tunnel as well, because a live local listener
	// never said anything about whether the published URL still reached it, and
	// that gap let a wedged tunnel keep answering ok while nothing could get in.
	mux.HandleFunc(healthPath, s.handleHealth)

	// MCP endpoint using stateless Streamable HTTP. Workspace state is tracked
	// separately by workspaceId, so transport sessions only add another failure
	// mode when a proxy or web client drops an Mcp-Session-Id between requests.
	handler := s.streamableMCPHandler()

	mux.Handle("/mcp", compressMiddleware(handler))

	// Only the header read is bounded: MCP calls stream for as long as the tool
	// needs, so a write or idle deadline would cut them off mid-answer.
	// The chat opens before the listener so the first call can carry messages.
	s.openChat()

	s.httpServer = &http.Server{
		Addr:              fmt.Sprintf("%s:%d", s.cfg.Host, s.cfg.Port),
		Handler:           s.loggingMiddleware(s.routes(mux)),
		ReadHeaderTimeout: 20 * time.Second,
	}

	// The port is bound before the tunnel starts: started first, a tunnel
	// stayed up when the bind failed, an orphan connector publishing whatever
	// held the port.
	listener, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		s.closeChat()
		return &ListenError{Addr: s.httpServer.Addr, Err: err}
	}

	// Background jobs a crashed or killed run left behind are stopped before
	// this one serves (TODO #351, #354): only once the port is this run's,
	// and only when the ledger's server is gone.
	s.sweepJobs()

	// Publishing the server is non-fatal: a local-only run is still useful.
	s.startedAt = time.Now()
	publish := s.publish
	if publish == nil {
		publish = s.startTunnel
	}
	// The tunnel opens beside the server, which serves at once: cloudflared
	// can take 11 s where the network's DNS leaves a TXT lookup unanswered,
	// and the whole start waited for it (TODO #90). It prints its banner
	// when it is up.
	s.publishInBackground(publish)

	// Lines typed at this terminal are chat messages to the agent. The reader
	// lives here rather than in main because it belongs to the process that
	// actually serves tools, and it only posts messages: nothing typed here can
	// run a command.
	s.startChatTerminal(os.Stdin, os.Stdout)

	// Telegram and the built-in agent, when the config asks for them.
	s.startBridges()

	// The roots follow config.json while the server runs. See roots.go.
	stopWatch := make(chan struct{})
	s.watchConfig(stopWatch)

	// Graceful shutdown on Ctrl+C or SIGTERM; a second Ctrl+C quits at once.
	idleConnsClosed := make(chan struct{})
	go func() {
		signals := make(chan os.Signal, 2)
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		<-signals
		go func() {
			<-signals
			s.quitNow()
			console().Warn("quitting at once")
			os.Exit(1)
		}()
		s.shutdown(stopWatch, shutdownGrace)
		close(idleConnsClosed)
	}()

	// A person reading a console wants one tidy block; a log collector wants
	// the structured lines. Pick by log format instead of printing both.
	if s.cfg.Logging.Format == config.LogText {
		s.printStartupSummary()
	} else {
		log.Info().
			Str("host", s.cfg.Host).
			Int("port", s.cfg.Port).
			Msg("listening")

		log.Info().
			Strs("allowed_roots", s.cfg.AllowedRoots).
			Msg("allowed roots")

		log.Info().
			Bool("skills", s.cfg.SkillsEnabled).
			Str("tool_mode", string(s.cfg.ToolMode)).
			Msg("configuration")
	}

	if err := s.httpServer.Serve(listener); err != http.ErrServerClosed {
		// No tunnel, and no background job, outlives the server.
		s.quitNow()
		return err
	}

	<-idleConnsClosed
	return nil
}

// publishInBackground runs publish (the tunnel's start) beside the caller
// and records its URL; the channel closes when it is done.
func (s *Server) publishInBackground(publish func() string) <-chan struct{} {
	done := make(chan struct{})
	s.publicMu.Lock()
	s.publishing = true
	s.publicMu.Unlock()
	go func() {
		defer close(done)
		url := publish()
		s.publicMu.Lock()
		s.tunnelURL, s.publishing = url, false
		s.publicMu.Unlock()
	}()
	return done
}

// publicURL is the tunnel's URL, empty until it is up (or with none).
func (s *Server) publicURL() string {
	url, _ := s.publicState()
	return url
}

// publicState is the tunnel's URL and whether it is still opening.
func (s *Server) publicState() (string, bool) {
	s.publicMu.Lock()
	defer s.publicMu.Unlock()
	return s.tunnelURL, s.publishing
}

// ListenError is an address the server could not listen on, kept apart so
// the command line can say what to do: a taken port is mostly another
// mcp-coder, already running.
type ListenError struct {
	Addr string
	Err  error
}

func (e *ListenError) Error() string {
	// "listen tcp 127.0.0.1:7676: bind: address already in use" names the
	// address a second time; the system's part is the reason.
	reason := e.Err
	var op *net.OpError
	if errors.As(e.Err, &op) && op.Err != nil {
		reason = op.Err
	}
	return fmt.Sprintf("cannot listen on %s: %v", e.Addr, reason)
}

func (e *ListenError) Unwrap() error { return e.Err }

// jobLedgerFile, in the state folder, notes the background jobs running.
const jobLedgerFile = "jobs-running.json"

// sweepJobs stops what the last run's ledger says it left running, then
// starts this run's ledger.
func (s *Server) sweepJobs() {
	if s.cfg.StateDir == "" {
		return
	}
	path := filepath.Join(s.cfg.StateDir, jobLedgerFile)
	stopped, owner := tools.SweepLeftJobs(path)
	if owner != 0 {
		// Another server uses this state folder: its ledger stays its own.
		s.ledgerOwner = owner
		log.Warn().Int("pid", owner).Msg("another mcp-coder uses this state folder; its jobs are left alone and this run keeps no ledger")
		return
	}
	s.sweptJobs = stopped
	if len(s.sweptJobs) > 0 {
		log.Warn().Strs("commands", s.sweptJobs).Msg("stopped background jobs the last run left running")
	}
	tools.SetJobLedger(path)
}

// quitNow stops what would outlive the process when it ends without the
// graceful shutdown (a second Ctrl+C, a Serve error): the tunnel, the
// background jobs' process groups and the chat log. Each is safe to stop
// twice, so it may run beside a shutdown already under way.
func (s *Server) quitNow() {
	s.stopBridges()
	s.stopTunnel()
	if n := tools.KillRunningJobs(); n > 0 {
		log.Info().Int("jobs", n).Msg("stopped background jobs")
	}
	s.closeChat()
}

// shutdownGrace is how long calls still running get to finish at shutdown.
const shutdownGrace = 5 * time.Second

// shutdown stops the server in the order that keeps it quiet. The tunnel goes
// first, so its supervisor knows the exit is wanted and starts no replacement.
// Background jobs go next: their ids live in memory, so after a restart
// nobody could read or stop them. Closing the chat wakes every long poll and
// chat wait, and the HTTP server then gets grace for calls still running
// before it closes what is left.
func (s *Server) shutdown(stopWatch chan struct{}, grace time.Duration) {
	text := s.cfg.Logging.Format == config.LogText
	if text {
		console().Blank()
		console().Step("shutting down (Ctrl+C again quits at once)")
	} else {
		log.Info().Msg("shutting down")
	}
	if s.chat != nil {
		// Calls answered from now on say the server is stopping, and chat
		// waits woken by closeChat say so instead of "no message" (TODO #1221).
		s.chat.restart.stopping.Store(true)
	}
	s.stopBridges()
	s.stopTunnel()
	if n := tools.KillRunningJobs(); n > 0 {
		log.Info().Int("jobs", n).Msg("stopped background jobs")
	}
	if stopWatch != nil {
		close(stopWatch)
	}
	s.closeChat()

	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if s.httpServer != nil {
		if err := s.httpServer.Shutdown(ctx); err != nil {
			log.Info().Err(err).Msg("closing the calls still running")
			_ = s.httpServer.Close()
		}
	}
	if text {
		console().OK("stopped")
	} else {
		log.Info().Msg("stopped")
	}
}

// summaryGroup is one titled block of the startup screen.
type summaryGroup struct {
	title string
	rows  []ui.Row
}

// startupGroups describes the startup screen: what is listening, what it can
// reach, which shell it will use, and how it is configured.
func (s *Server) startupGroups() []summaryGroup {
	// Where a client is pointed, not only where the server listens: a
	// client needs the /mcp, and 0.0.0.0 is no address to connect to.
	serving := []ui.Row{
		{Label: "Listening", Value: fmt.Sprintf("http://%s:%d", s.cfg.Host, s.cfg.Port)},
		{Label: "MCP", Value: s.localBase() + "/mcp"},
	}

	publicURL, publishing := s.publicState()
	if publicURL != "" {
		// Only the configured URL is stable. A fallback provider can hand back a
		// random one while a domain or a tunnel name sits unused in the config,
		// and calling that stable would invite a client to keep it.
		stability := "new URL after a restart"
		if s.cfg.Tunnel.Cloudflared != "" && publicURL == strings.TrimRight(s.cfg.PublicBaseURL, "/") {
			stability = "stable"
		}
		serving = append(serving, ui.Row{Label: "Public", Value: fmt.Sprintf("%s/mcp (%s)", publicURL, stability)})
	} else if publishing && s.cfg.Tunnel.Provider != config.TunnelOff && strings.TrimSpace(s.cfg.AuthToken) != "" {
		serving = append(serving, ui.Row{Label: "Public", Value: "opening the tunnel; its URL follows when it is up"})
	} else if s.cfg.Tunnel.Provider != config.TunnelOff && strings.TrimSpace(s.cfg.AuthToken) == "" {
		// The tunnel is on but refused to open without a token: said where
		// the public URL would be, with the command that fixes it.
		serving = append(serving,
			ui.Row{Label: "Public", Value: "not opened: no token is set"},
			ui.Row{Value: "make one: mcp-coder config token new, then restart"},
		)
	}

	// Silence on a local-only run, because the machine is the protection there.
	// Once a public URL exists the absence of a token is the most important
	// thing on this screen: it is a remote shell for anyone who finds it.
	// startTunnelWith opens no tunnel without a token, so the OPEN row is a
	// guard: it shows only if some other path ever publishes without one.
	switch {
	case s.cfg.AuthToken != "":
		serving = append(serving, ui.Row{Label: "Auth", Value: "bearer token required"})
	case publicURL != "":
		serving = append(serving,
			ui.Row{Label: "Auth", Value: "OPEN - anyone with the URL can run commands here"},
			ui.Row{Value: "close it: mcp-coder config token new, then restart"},
		)
	}

	var workspaces []ui.Row
	if len(s.cfg.AllowedRoots) == 0 {
		workspaces = append(workspaces, ui.Row{Label: "Roots", Value: "none configured"})
	}
	for i, root := range s.cfg.AllowedRoots {
		label := "Roots"
		if i > 0 {
			label = ""
		}
		workspaces = append(workspaces, ui.Row{Label: label, Value: root})
	}

	shell, fallback, err := tools.ShellStatus()
	switch {
	case err != nil:
		workspaces = append(workspaces, ui.Row{Label: "Shell", Value: fmt.Sprintf("unavailable: %v", err)})
	case fallback != "":
		workspaces = append(workspaces, ui.Row{Label: "Shell", Value: shell}, ui.Row{Value: fallback})
	default:
		workspaces = append(workspaces, ui.Row{Label: "Shell", Value: shell})
	}
	workspaces = append(workspaces, ui.Row{Label: "Skills", Value: skillsSummary(s.cfg.SkillsEnabled)})

	runtime := []ui.Row{
		{Label: "Tools", Value: fmt.Sprintf("%s mode, results %s", s.cfg.ToolMode, config.NormalizeResultMode(s.cfg.Results))},
		{Label: "Logs", Value: fmt.Sprintf("%s at %s level, request log %s",
			s.cfg.Logging.Format, s.cfg.Logging.Level, onOff(s.cfg.Logging.Requests))},
		// Which engines were found decides whether grep runs through ripgrep or
		// the native walk, so it belongs on this screen rather than behind a
		// tool call nobody thinks to make.
		{Label: "Engines", Value: tools.EngineSummary()},
		// The only place the chat is discoverable. A terminal looks like a log
		// until something says it is also an input.
		{Label: "Chat", Value: s.chatSummary()},
	}
	runtime = append(runtime, ui.Row{Label: "Telegram", Value: s.telegramSummary()}, ui.Row{Label: "Agent", Value: s.agentSummary()})
	if phone := s.phoneSummary(); phone != "" {
		runtime = append(runtime, ui.Row{Label: "Phone", Value: phone})
	}
	if n := len(s.sweptJobs); n > 0 {
		runtime = append(runtime, ui.Row{Label: "Jobs", Value: fmt.Sprintf("stopped %d background job(s) the last run left running: %s",
			n, strings.Join(s.sweptJobs, "; "))})
	}
	if s.ledgerOwner != 0 {
		runtime = append(runtime, ui.Row{Label: "Jobs", Value: fmt.Sprintf(
			"another mcp-coder (pid %d) uses this state folder: its jobs are left alone, and a crash of this one would leave its own", s.ledgerOwner)})
	}

	return []summaryGroup{
		{title: "Server", rows: serving},
		{title: "Workspace", rows: workspaces},
		{title: "Runtime", rows: runtime},
	}
}

func skillsSummary(enabled bool) string {
	if !enabled {
		return "off"
	}
	return "on: a root's .skills/ folder is listed when it is opened"
}

func (s *Server) printStartupSummary() {
	s.printStartupSummaryTo(console())
}

func (s *Server) printStartupSummaryTo(c *ui.Printer) {
	c.Title("MCP_CODER", version.String())
	for _, group := range s.startupGroups() {
		c.Section(group.title)
		rows := group.rows
		for i := range rows {
			if rows[i].Label == "Auth" && strings.HasPrefix(rows[i].Value, "OPEN") {
				rows[i].Value = c.Bad(rows[i].Value)
			}
		}
		c.Rows(rows...)
	}
	c.Blank()
}

func onOff(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}

func (s *Server) streamableMCPHandler() http.Handler {
	return mcp.NewStreamableHTTPHandler(
		func(r *http.Request) *mcp.Server {
			return s.createMcpServer()
		},
		&mcp.StreamableHTTPOptions{
			Stateless:                  true,
			JSONResponse:               true,
			DisableLocalhostProtection: true,
		},
	)
}

// startTunnel attempts to start a tunnel to expose the server publicly.
// Uses cloudflared, named (persistent) or quick (random URL).
// Returns the public URL if successful. Non-fatal.
// tunnelLogLines is how much provider output to keep for a failure report.
const tunnelLogLines = 12

// tunnelLog keeps the tail of a tunnel provider's output.
//
// Every line the provider printed used to go straight to the console, which is
// what buried the URL under cloudflared's banner and progress messages. The
// lines are now debug level, and the tail is printed only when the provider
// fails to produce a URL, so a failure is still explainable.
type tunnelLog struct {
	provider string
	mu       sync.Mutex
	lines    []string
}

func newTunnelLog(provider string) *tunnelLog {
	return &tunnelLog{provider: provider}
}

func (t *tunnelLog) add(line string) {
	log.Debug().Str("provider", t.provider).Msg(line)

	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, line)
	if len(t.lines) > tunnelLogLines {
		t.lines = t.lines[len(t.lines)-tunnelLogLines:]
	}
}

// report prints the captured tail, for when the provider returned no URL.
func (t *tunnelLog) report() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.lines) == 0 {
		return
	}

	c := console()
	c.Detail("last %s output:", t.provider)
	for _, line := range t.lines {
		c.Detail("  %s", line)
	}
}

// tail returns the last n captured lines, oldest first.
//
// Unlike report, this is for answering a question rather than printing a
// failure, so it hands the lines back instead of writing them to the console.
func (t *tunnelLog) tail(n int) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n <= 0 || len(t.lines) == 0 {
		return nil
	}
	if n > len(t.lines) {
		n = len(t.lines)
	}

	out := make([]string, n)
	copy(out, t.lines[len(t.lines)-n:])
	return out
}

func (s *Server) startTunnel() string {
	return s.startTunnelWith(s.startCloudflared)
}

// tunnelTry is how one try at opening the tunnel went: its URL, or what it
// said, and whether another try would only repeat it (final: no cloudflared,
// a named tunnel without a routable publicUrl or its credentials).
type tunnelTry struct {
	url   string
	why   string
	final bool
}

// openRetryDelays are the pauses between tries to open the tunnel: 10 s,
// 30 s, 1 min, then 2 min for as long as it does not open (TODO #189).
var openRetryDelays = []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute}

// openDelay is the pause after failed try n, counting from 1.
func (s *Server) openDelay(try int) time.Duration {
	delays := s.openDelays
	if len(delays) == 0 {
		delays = openRetryDelays
	}
	return delays[min(max(try, 1), len(delays))-1]
}

// startTunnelWith starts the configured tunnel. cloudflared is the only
// provider: a named tunnel gives a persistent URL, and without one it opens a
// quick tunnel with a random URL.
//
// A try that gives no URL is tried again until one does, the server serving
// locally meanwhile: cloudflared exits before its URL while the network's
// DNS is broken ("Couldn't resolve SRV record region1.v2.argotunnel.com"),
// and the server stayed local for good (Mike #4422, TODO #189). Each try is
// said on the console and shown on the chat page.
func (s *Server) startTunnelWith(startCloudflared func(try int) tunnelTry) string {
	if s.cfg.Tunnel.Provider == config.TunnelOff {
		return ""
	}
	// Published with no token, the server is a remote shell for whoever finds
	// its URL, and a fresh config has its tunnel on and no token: no tunnel
	// opens without one.
	if strings.TrimSpace(s.cfg.AuthToken) == "" {
		s.setTunnelState(tunnelOff, "refused: no auth token is set, and without one anyone with the URL could run commands here")
		console().Warn("No tunnel without a token: make one with mcp-coder config token new, then restart.")
		return ""
	}
	defer s.clearTunnelTries()
	for try := 1; ; try++ {
		if try > 1 {
			s.noteTunnelTry(try, time.Time{}, "")
		}
		res := startCloudflared(try)
		switch {
		case res.url != "":
			return res.url
		case s.tunnel.stopping.Load():
			return ""
		case res.final:
			console().Warn("cloudflared gave no URL: the server runs locally only.")
			return ""
		}
		why := res.why
		if why == "" {
			why = "cloudflared gave no URL"
		}
		delay := s.openDelay(try)
		s.setTunnelState(tunnelRestarting, why)
		s.noteTunnelTry(try+1, time.Now().Add(delay), why)
		console().Warn("tunnel try %d failed: %s; try %d in %s, serving locally meanwhile", try, why, try+1, chatAge(delay))
		if !s.waitBeforeRestart(delay) {
			s.setTunnelState(tunnelStopped, "")
			return ""
		}
	}
}

// startCloudflared creates a tunnel via cloudflared.
//
// A configured tunnel name means the account owns a hostname for this server
// already, so the named tunnel replaces the quick one rather than joining it.
func (s *Server) startCloudflared(try int) tunnelTry {
	if name := s.cfg.Tunnel.Cloudflared; name != "" {
		return s.startNamedCloudflared(name, try)
	}

	tunnelExe := findCloudflaredExecutable()
	if tunnelExe == "" {
		return tunnelTry{final: true}
	}

	c := console()
	if try == 1 {
		c.Blank()
		c.Step("Starting cloudflared tunnel")
		c.Detail("%s", tunnelExe)
	} else {
		c.Step("Tunnel try %d", try)
	}

	spec := quickTunnelSpec(tunnelExe, s.cfg.Host, s.cfg.Port)
	return tryOf(s.runTunnel(spec), spec.timeout, try)
}

// tryOf is how a try went, from its result. The provider's last lines are
// printed for the first try that failed only: every later one mostly
// repeats them, every 2 min (TODO #189).
func tryOf(res tunnelResult, timeout time.Duration, try int) tunnelTry {
	if res.url != "" {
		return tunnelTry{url: res.url}
	}
	if try == 1 && res.output != nil {
		res.output.report()
	}
	return tunnelTry{why: tryFailure(res, timeout)}
}

// quickTunnelURL is the address cloudflared prints for a quick tunnel.
var quickTunnelURL = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)

// quickTunnelSpec runs a quick tunnel to the server at host:port.
//
// cloudflared prints the URL as soon as trycloudflare.com hands one out, and
// only dials the edge after that: about 1 s later, or 11 s where plain DNS TXT
// goes unanswered (cloudflaredHint). Until a connection is registered every
// request to the URL fails, so the URL is kept from its line and the tunnel is
// up at the first "Registered tunnel connection", as a named one is.
func quickTunnelSpec(exe, host string, port int) tunnelSpec {
	return tunnelSpec{
		provider: "cloudflared",
		detail:   "quick tunnel",
		timeout:  namedTunnelTimeout,
		build: func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, exe, "tunnel", "--url", fmt.Sprintf("http://%s:%d", host, port))
		},
		matcher: func() func(string) string {
			var mu sync.Mutex
			url := ""
			return func(line string) string {
				mu.Lock()
				defer mu.Unlock()
				if found := quickTunnelURL.FindString(line); found != "" && url == "" {
					url = found
					return ""
				}
				if strings.Contains(line, namedTunnelReady) {
					return url
				}
				return ""
			}
		},
		hint: cloudflaredHint,
	}
}

// cloudflaredDNSHint explains the one slow start that is the network's: before
// it dials the edge, cloudflared looks up a DNS TXT record
// (cfd-features.argotunnel.com) and waits up to 10 s for it. Some networks drop
// plain DNS TXT queries altogether while DNS over TLS or HTTPS still answers.
const cloudflaredDNSHint = "the tunnel came up 10 s late: the network's DNS server leaves cloudflared's TXT lookup (cfd-features.argotunnel.com) unanswered; " +
	"the server served locally meanwhile. DNS over TLS or HTTPS for that server, or one that answers TXT, removes the wait"

// cloudflaredHint names the cause of a line in cloudflared's output that
// explains a slow start, or "".
func cloudflaredHint(line string) string {
	if strings.Contains(line, "Failed to fetch features") && strings.Contains(line, "timeout") {
		return cloudflaredDNSHint
	}
	return ""
}

// findCloudflaredExecutable reports where the connector is, or "" when there is
// none on this machine. The search itself lives in internal/tunnel, beside the
// code that can download a copy, so both agree on what counts as installed.
func findCloudflaredExecutable() string {
	return tunnel.FindCloudflared()
}

// tunnelBannerMinWidth keeps the banner from looking cramped around a short
// hostname.
const tunnelBannerMinWidth = 54

func printTunnelURL(url string) {
	lines := []string{
		"TUNNEL ACTIVE",
		"",
		"The MCP server URL for your client:",
		"  MCP  " + url + "/mcp",
	}

	c := console()
	c.Blank()
	c.BoxMin(tunnelBannerMinWidth, lines...)
	c.Blank()
}

// createMcpServer creates a new MCP server with all tools registered.
func (s *Server) createMcpServer() *mcp.Server {
	mcpServer := mcp.NewServer(
		&mcp.Implementation{Name: "mcp-coder", Version: version.String()},
		&mcp.ServerOptions{
			Instructions: s.serverInstructions(),
		},
	)

	// One hook in front of every tool call names the agent behind the call so
	// locks and jobs can be attributed. Doing it here means a tool added later
	// gets it without anyone remembering to wire it up. See callers.go.
	// Innermost: a panicking tool becomes an error answer, not a dead server.
	mcpServer.AddReceivingMiddleware(recoverMiddleware)
	mcpServer.AddReceivingMiddleware(callerMiddleware)
	mcpServer.AddReceivingMiddleware(slimListMiddleware)

	s.registerTools(mcpServer)

	// Outermost, so the caller layer above already sees repaired arguments.
	// The schema book is only needed until the middleware holds it.
	mcpServer.AddReceivingMiddleware(argumentMiddleware(bookFor(mcpServer)))
	books.Delete(mcpServer)

	// A background job that ended is announced once, on the next reply, so
	// the agent does not have to poll for it. Inside the chat layer, so a
	// user message still comes first.
	mcpServer.AddReceivingMiddleware(jobNoticeMiddleware)

	// Outside everything, so one top-level call delivers chat messages once,
	// batch included. See chat.go.
	mcpServer.AddReceivingMiddleware(s.chatMiddleware)

	// Last of all, the answer takes the shape the client can see whole,
	// chat notices included. See results.go.
	mcpServer.AddReceivingMiddleware(s.resultsMiddleware)
	// And outside everything, for a panic in the layers themselves.
	mcpServer.AddReceivingMiddleware(recoverMiddleware)
	return mcpServer
}

// registerTools registers all MCP_CODER tools on the MCP server.
func (s *Server) registerTools(server *mcp.Server) {
	names := s.toolNames()

	registerBatch(server)

	// open_workspace
	addTool(server,
		solo[SoloOpenWorkspaceInput](&mcp.Tool{
			Name:        "open_workspace",
			Description: "Open a project folder and get its workspaceId (empty path or 'default': the first allowed root). Reuse the id for every call there; 'latest' is your most recent one. Returns the project's AGENTS instructions, its .skills, its git state with uncommitted paths, and the TODO counts.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
		}),
		func(ctx context.Context, req *mcp.CallToolRequest, input OpenWorkspaceInput) (*mcp.CallToolResult, OpenWorkspaceOutput, error) {
			cc, _ := chatCallFrom(ctx)
			if cc.badKey {
				result := &mcp.CallToolResult{}
				result.SetError(errors.New(badKeyText))
				return result, OpenWorkspaceOutput{}, nil
			}
			tag := ""
			if name := cc.who(); name != "" {
				tag = s.chat.store.TagOf(name)
			}
			wsCtx, err := s.registry.OpenWorkspaceFor(input.Path, tag)
			if err != nil {
				result := &mcp.CallToolResult{}
				result.SetError(fmt.Errorf("failed to open workspace: %v", err))
				return result, OpenWorkspaceOutput{}, nil
			}
			// A joined agent gets an id of its own, so every call it makes
			// with it is known to be its (chat.go).
			id := workspace.WithAgentTag(wsCtx.Workspace.ID, tag)

			// The instructions go in the text, once: the model has to read
			// them, and the structured half only needs to say which files.
			var agentsFiles []AgentsFileOutput
			var text strings.Builder
			fmt.Fprintf(&text, "Opened %s at %s\n%s\nReuse this workspaceId (or \"latest\") in later calls; reopen only for another folder.",
				id, wsCtx.Workspace.Root, describeGitForOpen(wsCtx.Git))
			if cc.who() != "" {
				fmt.Fprintf(&text, " It names you (%s) on every call, so use it; plain \"latest\" is not yours (\"latest.%s\" is).", cc.who(), tag)
			}
			for _, f := range wsCtx.AgentsFiles {
				path := workspace.FormatPath(f.Path, wsCtx.Workspace.Root)
				agentsFiles = append(agentsFiles, AgentsFileOutput{Path: path})
				fmt.Fprintf(&text, "\n--- %s ---\n%s", path, strings.TrimRight(f.Content, "\n"))
				if f.Note != "" {
					fmt.Fprintf(&text, "\n[%s: %s]", path, f.Note)
				}
			}
			var availableAgentsFiles []AvailableAgentsFileOutput
			var more []string
			for _, f := range wsCtx.AvailableAgentsFiles {
				path := workspace.FormatPath(f.Path, wsCtx.Workspace.Root)
				availableAgentsFiles = append(availableAgentsFiles, AvailableAgentsFileOutput{Path: path})
				more = append(more, path)
			}
			if len(more) > 0 {
				fmt.Fprintf(&text, "\nMore instruction files; read one before working under its folder: %s", strings.Join(more, ", "))
			}
			if wsCtx.AvailableAgentsCut != "" {
				fmt.Fprintf(&text, "\nThe list of instruction files may be incomplete: %s; glob **/AGENTS.md finds the others.", wsCtx.AvailableAgentsCut)
			}
			if skills := describeSkills(wsCtx.Workspace.Root, s.cfg.SkillsEnabled); skills != "" {
				text.WriteString("\n" + skills)
			}
			// After a context reset this is where the agent starts again,
			// so the open requests are named here.
			if s.chat != nil {
				if items := s.chat.store.Todos(); len(items) > 0 {
					text.WriteString("\n" + todoCounts(items) + " The open items: todo.")
				}
				if line := s.notJoinedLine(cc); line != "" {
					text.WriteString("\n" + line)
				}
			}
			resultText := text.String()

			return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: resultText}},
				}, OpenWorkspaceOutput{
					WorkspaceID:          id,
					Root:                 wsCtx.Workspace.Root,
					AgentsFiles:          agentsFiles,
					AvailableAgentsFiles: availableAgentsFiles,
					Git:                  wsCtx.Git,
				}, nil
		},
	)

	// read
	addTool(server,
		&mcp.Tool{
			Name:        names.Read,
			Description: fmt.Sprintf("Read a file (path) or up to 20 (paths). Content shares maxBytes and is cut between lines. Each file reports totalLines, startLine, endLine, isTruncated and nextLine (continue with offset nextLine), and its sha256 for expectedSha256 on %s or %s. outline lists declarations with line numbers; metadataOnly returns size, lines and sha256 only.", names.Edit, names.Write),
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
		},
		workspaceTool(s, func(in tools.ReadInput) (string, []string) { return in.WorkspaceID, []string{in.Path} }, tools.ReadFile),
	)

	// write
	addTool(server,
		&mcp.Tool{
			Name:        names.Write,
			Description: fmt.Sprintf("Create or overwrite a whole file; prefer %s for changes. expectedSha256 from an earlier read, write or edit refuses a file changed since. contentBase64 stores bytes exactly: text hard to escape, or binary data. Returns the new sha256.", names.Edit),
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(true),
				IdempotentHint:  false,
				OpenWorldHint:   boolPtr(false),
			},
		},
		writingTool(s, func(in tools.WriteInput) (string, []string) { return in.WorkspaceID, []string{in.Path} }, tools.WriteFile),
	)

	// download
	addTool(server,
		&mcp.Tool{
			Name:        "download",
			Description: "Copy a file off this machine in byte ranges: dataBase64 in the structured output (4 MiB per call by default, at most 8 MiB), chunkSha256, nextOffset, and the file's sha256 with the last chunk.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
		},
		workspaceTool(s, func(in tools.DownloadInput) (string, []string) { return in.WorkspaceID, []string{in.Path} }, tools.Download),
	)

	// mkdir
	addTool(server,
		&mcp.Tool{
			Name:        names.Mkdir,
			Description: "Create a directory and any missing parents.",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(false),
				IdempotentHint:  true,
				OpenWorldHint:   boolPtr(false),
			},
		},
		writingTool(s, func(in tools.MkdirInput) (string, []string) { return in.WorkspaceID, []string{in.Path} }, tools.MakeDirectory),
	)

	// move
	addTool(server,
		&mcp.Tool{
			Name:        names.Move,
			Description: "Move or rename a file or directory; missing parent directories are created.",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(true),
				IdempotentHint:  false,
				OpenWorldHint:   boolPtr(false),
			},
		},
		writingTool(s, func(in tools.MoveInput) (string, []string) {
			return in.WorkspaceID, []string{in.SourcePath, in.TargetPath}
		}, tools.MovePath),
	)

	// remove
	addTool(server,
		&mcp.Tool{
			Name:        names.Remove,
			Description: "Delete a file or directory: recursive for a non-empty one, dryRun to list what would go. Read-only entries are handled; a path held open is retried, then reported. The workspace root and .git are refused.",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(true),
				IdempotentHint:  false,
				OpenWorldHint:   boolPtr(false),
			},
		},
		writingTool(s, func(in tools.RemoveInput) (string, []string) { return in.WorkspaceID, []string{in.Path} }, tools.RemovePath),
	)

	// edit
	addTool(server,
		&mcp.Tool{
			Name:        names.Edit,
			Description: fmt.Sprintf("Replace exact text in one file; prefer it to %s for changes. Each oldText must match once, unless replaceAll or expectedOccurrences. All edits apply or none: a failure leaves the file as it was and reports each edit's status and the closest text found. For one change pass oldText and newText at the top level; the Base64 forms avoid JSON escaping. expectedSha256 refuses a file changed since you read it; dryRun shows where edits would land.", names.Write),
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(true),
				IdempotentHint:  false,
				OpenWorldHint:   boolPtr(false),
			},
		},
		writingTool(s, func(in tools.EditInput) (string, []string) { return in.WorkspaceID, []string{in.Path} }, tools.EditFile),
	)

	// Full mode tools: grep, glob, ls
	if s.cfg.ToolMode == config.ToolModeFull {
		// grep
		addTool(server,
			&mcp.Tool{
				Name:        names.Grep,
				Description: "Search file contents for a Go regular expression. Lines are clipped at 400 bytes. No match comes with filesSearched and the root walked; complete, truncated and stopReason flag a partial search. Version control, dependency and build folders are skipped.",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
			},
			workspaceTool(s, func(in tools.GrepInput) (string, []string) { return in.WorkspaceID, nil }, tools.GrepFiles),
		)

		// glob
		addTool(server,
			&mcp.Tool{
				Name:        names.Glob,
				Description: "Find files by glob pattern (** spans folders) and get workspace-relative paths. complete, truncated and stopReason flag a partial list.",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
			},
			workspaceTool(s, func(in tools.GlobInput) (string, []string) { return in.WorkspaceID, nil }, tools.FindFiles),
		)

		// ls
		addTool(server,
			&mcp.Tool{
				Name:        names.Ls,
				Description: "List one page of a directory in name order: name, type, size, modifiedAt. When truncated, pass nextOffset back as offset; the totals count the whole directory.",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
			},
			workspaceTool(s, func(in tools.LsInput) (string, []string) { return in.WorkspaceID, nil }, tools.ListDirectory),
		)
	}

	// bash (the shell that was configured, or the best one detected)
	shellHint := tools.ShellHint()
	bashDesc := fmt.Sprintf(
		"Run a shell command in the workspace. %s Use it for tests, builds and git; read files with %s and change them with %s, %s, %s, %s and %s, not with %s.",
		shellHint, names.Read, names.Edit, names.Write, names.Mkdir, names.Move, names.Remove, names.Bash,
	)
	if s.cfg.ToolMode == config.ToolModeMinimal {
		bashDesc = fmt.Sprintf(
			"Run a shell command in the workspace. %s In minimal tool mode %s, %s and %s are off: search and list with shell commands, but read files with %s and change or delete them with the file tools, not the shell.",
			shellHint, names.Grep, names.Glob, names.Ls, names.Read,
		)
	}

	addTool(server,
		solo[SoloBashInput](&mcp.Tool{
			Name:        names.Bash,
			Description: bashDesc,
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(true),
				IdempotentHint:  false,
				OpenWorldHint:   boolPtr(true),
			},
		}),
		writingTool(s, func(in tools.BashInput) (string, []string) { return in.WorkspaceID, nil }, tools.RunBash),
	)

	// job_status, job_kill and job_status (no jobId) are the read and stop side of a
	// background command. They take a jobId rather than a workspaceId, so a
	// reconnecting client can still reach a job it started earlier.
	addTool(server,
		&mcp.Tool{
			Name:        "job_status",
			Description: fmt.Sprintf("Show a background job of %s and its output: pass nextLine as sinceLine for new lines only; wait blocks until it ends (not sleep). Without jobId it lists the jobs, or with wait follows yours.", names.Bash),
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
		},
		tools.JobStatus,
	)

	addTool(server,
		&mcp.Tool{
			Name:        "job_kill",
			Description: "Stop a background job and all it started; one that already ended is reported.",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(true),
				IdempotentHint:  true,
				OpenWorldHint:   boolPtr(false),
			},
		},
		tools.JobKill,
	)

	// list_roots
	// recent_changes answers "what have I actually written?" from the server's
	// own journal, which outlives the caller's memory of its own session.
	addTool(server,
		&mcp.Tool{
			Name:        "recent_changes",
			Description: "Files this server changed with its write, edit, move, remove and mkdir tools, newest first, checked against git's uncommitted paths. unexplainedDirtyPaths are uncommitted paths it never wrote: the only evidence that something else changed the tree. Kept in memory (the last 1000 changes), so it is empty after a restart.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
		},
		workspaceTool(s, func(in tools.RecentChangesInput) (string, []string) { return in.WorkspaceID, nil }, tools.RecentChanges),
	)

	addTool(server,
		&mcp.Tool{
			Name:        "list_roots",
			Description: "List the project folders this server allows, with their git branch: where open_workspace can go.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
		},
		func(ctx context.Context, req *mcp.CallToolRequest, input ListRootsInput) (*mcp.CallToolResult, ListRootsOutput, error) {
			roots := workspace.DescribeRoots(s.registry.AllowedRoots(), s.registry.DefaultRoot())

			lines := make([]string, 0, len(roots)+1)
			for _, root := range roots {
				var details []string
				if root.IsDefault {
					details = append(details, "default")
				}
				if !root.Exists {
					details = append(details, "missing")
				}
				switch {
				case root.IsGitRepo && root.Branch != "":
					details = append(details, "git "+root.Branch)
				case root.IsGitRepo:
					details = append(details, "git")
				}

				line := root.Path
				if len(details) > 0 {
					line += "  (" + strings.Join(details, ", ") + ")"
				}
				lines = append(lines, line)
			}
			lines = append(lines, "Open one of these with open_workspace; path default opens the default root.")

			text := strings.Join(lines, "\n")
			return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: text}},
				}, ListRootsOutput{
					Roots:  roots,
					Result: text,
				}, nil
		},
	)

	// chat is the agent's side of the conversation. User messages also ride
	// on every tool reply (chat.go), so the tool is for talking and waiting.
	addTool(server,
		solo[SoloChatInput](&mcp.Tool{
			Name:        "chat",
			Description: soloChatDescription,
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(false),
				IdempotentHint:  false,
				OpenWorldHint:   boolPtr(false),
			},
		}),
		s.chatTool,
	)

	// todo is the TODO list the agent shares with the user. See todo.go.
	addTool(server,
		solo[SoloTodoInput](&mcp.Tool{
			Name:        "todo",
			Description: soloTodoDescription,
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(false),
				IdempotentHint:  false,
				OpenWorldHint:   boolPtr(false),
			},
		}),
		s.todoTool,
	)

	// memory keeps the agent's long-term notes. See memory.go.
	addTool(server,
		&mcp.Tool{
			Name:        "memory",
			Description: memoryToolDescription,
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: boolPtr(false),
				IdempotentHint:  false,
				OpenWorldHint:   boolPtr(false),
			},
		},
		s.memoryTool,
	)

	// engines reports the external binaries this server will use in place of its
	// own implementations, and why one is missing when it is.
	// The engine-backed analysis tools follow the same rule as grep, glob and
	// ls: minimal tool mode keeps the tool list short, and the shell is there
	// for anyone who wants jq or tokei directly.
	if s.cfg.ToolMode == config.ToolModeFull {
		addTool(server,
			&mcp.Tool{
				Name:        "json_query",
				Description: "Run a jq filter over a JSON file (path) or inline json and get just the answer, instead of reading a big file. A filter that matches nothing says so. Requires jq.",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
			},
			workspaceTool(s, func(in tools.JSONQueryInput) (string, []string) { return in.WorkspaceID, []string{in.Path} }, tools.JSONQuery),
		)

		addTool(server,
			&mcp.Tool{
				Name:        "code_stats",
				Description: "Count lines of code per language with tokei, for the workspace or a path in it: the quick way to size a repository. Hidden and .gitignored files are skipped unless includeIgnored. Requires tokei.",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
			},
			workspaceTool(s, func(in tools.CodeStatsInput) (string, []string) { return in.WorkspaceID, []string{in.Path} }, tools.CodeStats),
		)

		addTool(server,
			&mcp.Tool{
				Name:        "ast_grep",
				Description: fmt.Sprintf("Search or rewrite code by syntax with ast-grep: the pattern matches however the code is laid out, which %s cannot. rewrite previews the replacement and apply writes it: one mechanical change across many files, where %s needs a block per site. Requires ast-grep.", names.Grep, names.Edit),
				Annotations: &mcp.ToolAnnotations{
					ReadOnlyHint:    false,
					DestructiveHint: boolPtr(true),
					IdempotentHint:  false,
					OpenWorldHint:   boolPtr(false),
				},
			},
			changingTool(s, func(in tools.AstGrepInput) (string, []string) { return in.WorkspaceID, []string{in.Path} },
				func(in tools.AstGrepInput) bool { return in.Apply }, tools.AstGrepRun),
		)
	}

	// server_status answers "is the tunnel still up", which nothing could
	// answer before: /healthz proved only that the local listener was alive,
	// and a dead provider left the published URL in place, so a caller that
	// could not reach the server had no way to tell a problem at its own end
	// from a tunnel that had exited an hour ago.
	addTool(server,
		&mcp.Tool{
			Name:        "server_status",
			Description: "This server's health: version, uptime, the public tunnel (state off, up, restarting, down or stopped; restarts; lastExit), and the chat and TODO counts. Takes no workspaceId.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)},
		},
		func(ctx context.Context, req *mcp.CallToolRequest, input ServerStatusInput) (*mcp.CallToolResult, ServerStatusOutput, error) {
			if input.Help {
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: callCard(names)}},
				}, s.serverStatus(0), nil
			}
			if input.RefreshEngines {
				tools.ResetEngines()
			}
			out := s.serverStatus(input.RecentLines)
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: out.Result}},
			}, out, nil
		},
	)

	// mcp_call
	addTool(server,
		&mcp.Tool{
			Name:        "mcp_call",
			Description: "Call a tool of another MCP server on this machine (loopback only) and get its content as is, images included. Without tool, lists its tools.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), IdempotentHint: false, OpenWorldHint: boolPtr(false)},
		},
		workspaceTool(s, func(in tools.McpCallInput) (string, []string) { return in.WorkspaceID, []string{in.ConfigFile} }, tools.McpCall),
	)
}

// ToolNames holds the tool naming configuration.
type ToolNames struct {
	Read   string
	Write  string
	Mkdir  string
	Move   string
	Remove string
	Edit   string
	Grep   string
	Glob   string
	Ls     string
	Bash   string
}

func (s *Server) toolNames() ToolNames {
	return ToolNames{
		Read:   "read",
		Write:  "write",
		Mkdir:  "mkdir",
		Move:   "move",
		Remove: "remove",
		Edit:   "edit",
		Grep:   "grep",
		Glob:   "glob",
		Ls:     "ls",
		Bash:   "bash",
	}
}

func (s *Server) serverInstructions() string {
	names := s.toolNames()
	agentsMd := "follow what open_workspace returns: read an instruction file it lists before working under its folder"
	if s.cfg.SkillsEnabled {
		agentsMd += ", and the matching SKILL.md before working in an area a skill covers"
	}
	minimal := ""
	if s.cfg.ToolMode == config.ToolModeMinimal {
		minimal = fmt.Sprintf(" In minimal tool mode %s, %s and %s are off: search and list with %s.", names.Grep, names.Glob, names.Ls, names.Bash)
	}

	return "Be concise and to the point in every message.\n" +
		"You are the only agent on this server. The user reaches you through the chat (page, terminal or Telegram); their messages arrive on tool replies and outrank your plan: answer with chat say.\n" +
		"What survives a lost session: these instructions, the TODO list with its notes, and memory. Keep every user request on the todo list and its note current (decision, commit, next step); read memory first, and save to it what is worth knowing next time.\n" +
		"Start with list_roots, then open_workspace; " + agentsMd + "." + minimal + "\n" +
		soloWorkflow +
		desktopRule() + " server_status {help:true} gives a call card."
}

// soloWorkflow is how the one agent works here, said once per session.
const soloWorkflow = "Workflow:\n" +
	"- Long or noisy commands (builds, test suites, servers) run with bash {background: true}; you are told when they end, so keep working meanwhile instead of waiting.\n" +
	"- Gates: the repository's AGENTS.md names its gate; without one, run the formatter, the linter and the tests before you call work done.\n" +
	"- Git: work on a branch, never rewrite history you reported, commit messages say why.\n" +
	"- Installs: dev tools only; nothing system-wide (services, PATH, drivers) without the user's OK.\n" +
	"- Chat: short, result first. Ack what you read; wait with chat {wait: 60} only when you truly need an answer.\n"

// desktopRule keeps this machine the user's: the line for its system.
func desktopRule() string {
	if runtime.GOOS == "windows" {
		return "This machine is the user's desktop: test windows on a hidden desktop or minimized without focus; no message boxes, toasts, flashing, clipboard writes or sound; APPDATA and TEMP redirect neither the registry nor known folders, so a program's own data-folder switch is the way; stop by Windows PID (taskkill /PID <pid> /T: an MSYS PID from Git Bash is not one); never touch the user's own profiles or data, unless they ask."
	}
	return "This machine is the user's desktop: run builds, tests and programs without their display, browser, session bus or sound (DISPLAY= WAYLAND_DISPLAY= BROWSER=true, a bus of your own, a null audio device), and never touch the user's own profiles or data, unless they ask."
}

// prefixNotice puts a workspace recovery notice in front of a successful tool
// result, so a caller whose workspaceId went stale learns that the root moved
// before it reads any paths in the output.
func prefixNotice(result *mcp.CallToolResult, ws *workspace.Workspace) *mcp.CallToolResult {
	if ws == nil || ws.Notice == "" || result == nil || result.IsError {
		return result
	}

	result.Content = append([]mcp.Content{&mcp.TextContent{Text: ws.Notice}}, result.Content...)
	return result
}

func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		stopWatchdog := func() {}
		// A long poll is slow on purpose; warning about it would bury the
		// chat typed at this terminal under log lines.
		if !isLongPoll(r) {
			stopWatchdog = warnWhenSlow(r.Method, r.URL.Path)
		}
		next.ServeHTTP(w, r)
		stopWatchdog()

		path := r.URL.Path
		if !s.cfg.Logging.Requests {
			return
		}

		// Discovery and CORS preflight probes are most of the traffic and say
		// nothing about what the client is doing, so they stay at debug even
		// when request logging is on.
		event := log.Info
		if isDiscoveryRequest(r.Method, path) {
			event = log.Debug
		}

		event().
			Str("method", r.Method).
			Str("path", path).
			Str("remote_addr", r.RemoteAddr).
			Dur("duration_ms", time.Since(start)).
			Msg("http_request")
	})
}

// slowRequestAfter is how long a request may run before the server says so.
var slowRequestAfter = 10 * time.Second

// warnWhenSlow logs once if a request is still running after slowRequestAfter,
// and returns a function that cancels the warning when the request finishes. A
// request that hangs never reaches the completion log, so without this a
// stalled call leaves no trace at all.
func warnWhenSlow(method, path string) func() {
	timer := time.AfterFunc(slowRequestAfter, func() {
		log.Warn().
			Str("method", method).
			Str("path", path).
			Dur("running_ms", slowRequestAfter).
			Msg("http_request_slow")
	})
	return func() { timer.Stop() }
}

// isDiscoveryRequest reports whether a request is a client probe rather than
// real MCP traffic: metadata endpoints, OAuth discovery, and CORS preflights.
func isDiscoveryRequest(method, path string) bool {
	if method == http.MethodOptions {
		return true
	}
	for _, prefix := range []string{
		"/.well-known/",
		"/oauth/",
		"/authorize",
		"/token",
		"/favicon.ico",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// describeGitForOpen renders the repository state for the text summary of an
// opened workspace. Uncommitted work is worth seeing before the first edit
// rather than after a confusing conflict.
func describeGitForOpen(state workspace.GitState) string {
	report := "Git: " + state.Summary
	if state.DirtyCount > 0 && len(state.DirtyPaths) > 0 {
		report += "\nUncommitted before this call: " + strings.Join(state.DirtyPaths, ", ")
		if state.DirtyPathsTruncated {
			report += fmt.Sprintf(" ...and %d more", state.DirtyCount-len(state.DirtyPaths))
		}
		report += " (recent_changes says which of it this server wrote)"
	}
	return report
}

// --- types ---

type OpenWorkspaceInput struct {
	Path string `json:"path" jsonschema:"Absolute path of the project folder; empty or 'default' opens the first allowed root (see list_roots)."`
	As   string `json:"as,omitempty" jsonschema:"Your chat key, once you joined: the workspaceId returned then names you."`
}

type ListRootsInput struct{}

type ListRootsOutput struct {
	Roots  []workspace.RootInfo `json:"roots" jsonschema:"Configured roots, in the order this server accepts them."`
	Result string               `json:"-"`
}

type OpenWorkspaceOutput struct {
	WorkspaceID          string                      `json:"workspaceId"`
	Root                 string                      `json:"root"`
	AgentsFiles          []AgentsFileOutput          `json:"agentsFiles,omitempty" jsonschema:"Instruction files loaded on open; their content is in the text answer."`
	AvailableAgentsFiles []AvailableAgentsFileOutput `json:"availableAgentsFiles,omitempty"`
	Git                  workspace.GitState          `json:"git" jsonschema:"Repository state at the moment the workspace was opened. A non-zero dirtyCount means uncommitted work was already there before you touched anything; recent_changes says whether this server process wrote it."`
}

type AgentsFileOutput struct {
	Path string `json:"path"`
}

type AvailableAgentsFileOutput struct {
	Path string `json:"path"`
}

// workspaceTool adapts a tool that works inside a workspace root to an MCP
// handler. It resolves workspaceId, checks every non-empty path the call names
// against that root, reports a failure as a tool error, and puts the recovery
// notice in front of a successful result. Handlers used to repeat these steps
// one by one.
func workspaceTool[In, Out any](
	s *Server,
	scope func(In) (workspaceID string, paths []string),
	run func(ctx context.Context, req *mcp.CallToolRequest, input In, root string) (*mcp.CallToolResult, Out, error),
) func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error) {
	return changingTool(s, scope, nil, run)
}

// writingTool is workspaceTool for a tool that always changes files or runs
// commands (write, edit, move, remove, mkdir, bash).
func writingTool[In, Out any](
	s *Server,
	scope func(In) (workspaceID string, paths []string),
	run func(ctx context.Context, req *mcp.CallToolRequest, input In, root string) (*mcp.CallToolResult, Out, error),
) func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error) {
	return changingTool(s, scope, func(In) bool { return true }, run)
}

// changingTool is workspaceTool where changes reports whether this call
// changes files or runs commands (nil: never). Such a call refuses a
// workspace that is the default root only by fallback (workspace.Fallback):
// the default root may be any folder, and the caller never chose it.
func changingTool[In, Out any](
	s *Server,
	scope func(In) (workspaceID string, paths []string),
	changes func(In) bool,
	run func(ctx context.Context, req *mcp.CallToolRequest, input In, root string) (*mcp.CallToolResult, Out, error),
) func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		workspaceID, paths := scope(input)
		ws, err := s.registry.GetWorkspace(workspaceID)
		if err == nil && ws.Fallback && changes != nil && changes(input) {
			err = fmt.Errorf("workspaceId %q names no workspace of yours, so it would fall back to the default root %s, "+
				"and this call changes files or runs commands there; nothing was done. "+
				"Call open_workspace with your folder (and your key as), then use the workspaceId it returns", workspaceID, ws.Root)
		}
		if err == nil {
			for _, path := range paths {
				if strings.TrimSpace(path) == "" {
					continue
				}
				if _, err = s.registry.ResolvePath(ws, path); err != nil {
					break
				}
			}
		}
		if err != nil {
			var none Out
			result := &mcp.CallToolResult{}
			result.SetError(err)
			return result, none, nil
		}

		res, out, err := run(ctx, req, input, ws.Root)
		return prefixNotice(res, ws), out, err
	}
}
