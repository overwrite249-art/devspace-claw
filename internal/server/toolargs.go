package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Language models fill in tool arguments by writing JSON, and the ways they get
// it slightly wrong are few and predictable:
//
//   - a nested array or object sent as a string that contains JSON
//     ("edits": "[{\"oldText\": ...}]"), usually because the quotes inside were
//     escaped once too often;
//   - a number or boolean sent as a string ("limit": "20", "dryRun": "true");
//   - an optional field sent as null;
//   - one value where a list of such values is expected ("remove": 3 for
//     [3], "add": "text" for ["text"], one object for a list of objects);
//   - a key spelled workspace_id or workspaceID instead of workspaceId;
//   - the whole arguments object sent as a string.
//
// Each of those has exactly one sensible reading, so rejecting them only costs
// the caller a round trip. This layer repairs them before the SDK validates the
// call, guided by the tool's own input schema so that a string which is
// supposed to be a string (file content that happens to be JSON) is never
// touched.

// schemaBook remembers the input schema of every tool registered on one server.
type schemaBook struct {
	mu      sync.RWMutex
	schemas map[string]*jsonschema.Schema
}

var books sync.Map // *mcp.Server -> *schemaBook

func bookFor(server *mcp.Server) *schemaBook {
	if b, ok := books.Load(server); ok {
		return b.(*schemaBook)
	}
	b, _ := books.LoadOrStore(server, &schemaBook{schemas: map[string]*jsonschema.Schema{}})
	return b.(*schemaBook)
}

func (b *schemaBook) set(name string, schema *jsonschema.Schema) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.schemas[name] = schema
}

func (b *schemaBook) get(name string) *jsonschema.Schema {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.schemas[name]
}

// addTool registers a typed tool exactly like mcp.AddTool and remembers its
// input schema for argument repair.
func addTool[In, Out any](server *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) {
	if tool.InputSchema == nil {
		if schema, err := jsonschema.For[In](nil); err == nil {
			tool.InputSchema = schema
		}
	}
	if schema, ok := tool.InputSchema.(*jsonschema.Schema); ok {
		bookFor(server).set(tool.Name, schema)
	}
	mcp.AddTool(server, tool, handler)
}

// argumentMiddleware repairs a tool call's arguments and, when validation still
// fails, explains how to send them correctly.
func argumentMiddleware(book *schemaBook) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		var self mcp.MethodHandler
		self = func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if !ok || call.Params == nil {
				return next(ctx, method, req)
			}
			if call.Params.Name == batchToolName {
				// Each call inside goes back through this same handler, so it is
				// repaired, attributed and hinted like a call made on its own.
				return runBatch(ctx, self, book, call), nil
			}
			schema := book.get(call.Params.Name)
			if schema == nil {
				return next(ctx, method, req)
			}
			repaired, changed := repairArguments(call.Params.Arguments, schema)
			if changed {
				call.Params.Arguments = repaired
			}
			result, err := next(ctx, method, req)
			if toolResult, ok := result.(*mcp.CallToolResult); ok && toolResult != nil && toolResult.IsError {
				addArgumentHint(toolResult, call.Params.Name, schema)
				// A failed call has no result to structure; the SDK fills the
				// output type's zero value, which is only noise on the wire.
				toolResult.StructuredContent = nil
			}
			return result, err
		}
		return self
	}
}

// addArgumentHint answers the SDK's terse schema-validation error. A missing
// or an unknown argument is said in the tool's words, with what to send; any
// other slip keeps the SDK's text and gets a hint about JSON values. An
// mcp_call error is another server's, in its words, so it stays as it is.
func addArgumentHint(result *mcp.CallToolResult, tool string, schema *jsonschema.Schema) {
	if tool == "mcp_call" {
		return
	}
	for _, content := range result.Content {
		text, ok := content.(*mcp.TextContent)
		if !ok || !strings.HasPrefix(text.Text, "validating \"arguments\"") {
			continue
		}
		if words, ok := argumentProblem(tool, text.Text, schema); ok {
			text.Text = words
			return
		}
		hint := "\nHint: send arguments as one JSON object; arrays and objects as real JSON values, not strings."
		switch tool {
		case "write":
			hint += " If the text is hard to escape, send it as contentBase64."
		case "edit":
			hint += " For one change pass oldText and newText at the top level; if the text is hard to escape use oldTextBase64 and newTextBase64."
		}
		text.Text += hint
		return
	}
}

// argumentProblem words the two slips an agent makes most, found at the top
// level of the arguments: "read needs workspaceId: From open_workspace." and
// "read has no argument "offest"; did you mean offset?", with the arguments
// the tool takes.
func argumentProblem(tool, text string, schema *jsonschema.Schema) (string, bool) {
	rest, ok := strings.CutPrefix(text, "validating \"arguments\": validating root: ")
	if !ok || schema == nil {
		return "", false
	}
	// A slip inside a list's entries (todo's set, edit's edits) comes after
	// the schema paths walked to it, "validating /properties/set: validating
	// /properties/set/items: …"; the last one names where it is.
	subject, takes := tool, tool+" takes"
	root := schema
	for {
		seg, ok := strings.CutPrefix(rest, "validating /")
		if !ok {
			break
		}
		path, after, found := strings.Cut(seg, ": ")
		if !found {
			return "", false
		}
		inner, prop, entry := schemaAt(root, path)
		if inner == nil {
			return "", false
		}
		schema, rest = inner, after
		if entry {
			subject, takes = tool+": an entry of "+prop, "An entry of "+prop+" takes"
		} else {
			subject, takes = tool+": "+prop, prop+" takes"
		}
	}
	names := quotedNames(rest)
	if len(names) == 0 {
		return "", false
	}
	var b strings.Builder
	switch {
	case strings.HasPrefix(rest, "required: missing properties: "):
		for i, name := range names {
			if i > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "%s needs %s", subject, name)
			switch prop := schema.Properties[name]; {
			case prop != nil && prop.Description != "":
				b.WriteString(": " + prop.Description)
			case name == "workspaceId":
				// Said here, not in every tool's schema (TODO #171).
				b.WriteString(": From open_workspace.")
			}
		}
	case strings.HasPrefix(rest, "unexpected additional properties "):
		known := propertyNames(schema)
		for _, name := range names {
			fmt.Fprintf(&b, "%s has no argument %q", subject, name)
			if near := nearestName(name, known); near != "" {
				fmt.Fprintf(&b, "; did you mean %s?", near)
			}
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%s: %s.", takes, strings.Join(known, ", "))
	default:
		return "", false
	}
	return b.String(), true
}

// schemaAt walks a schema path the validator names ("properties/set/items")
// and says which property it ends in and whether at one of its entries.
func schemaAt(root *jsonschema.Schema, path string) (schema *jsonschema.Schema, prop string, entry bool) {
	schema = root
	parts := strings.Split(path, "/")
	for i := 0; i < len(parts) && schema != nil; i++ {
		switch parts[i] {
		case "properties":
			if i+1 >= len(parts) {
				return nil, "", false
			}
			i++
			prop, entry = parts[i], false
			schema = schema.Properties[prop]
		case "items":
			schema, entry = schema.Items, true
		default:
			return nil, "", false
		}
	}
	return schema, prop, entry
}

var quotedName = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// quotedNames reads the names the SDK quoted, as Go's %q writes them.
func quotedNames(s string) []string {
	var names []string
	for _, q := range quotedName.FindAllString(s, -1) {
		if name, err := strconv.Unquote(q); err == nil {
			names = append(names, name)
		}
	}
	return names
}

// propertyNames lists a schema's properties in their declared order.
func propertyNames(schema *jsonschema.Schema) []string {
	var names []string
	for _, name := range schema.PropertyOrder {
		if _, ok := schema.Properties[name]; ok {
			names = append(names, name)
		}
	}
	if len(names) == len(schema.Properties) {
		return names
	}
	names = names[:0]
	for name := range schema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// nearestName is the argument an unknown one most likely meant: another
// tool's name for it, or a spelling two edits away.
func nearestName(name string, known []string) string {
	key := squashKey(name)
	for _, target := range append(argumentAliases[key], argumentHints[key]...) {
		if slices.Contains(known, target) {
			return target
		}
	}
	best, bestDistance := "", 3
	for _, candidate := range known {
		if d := editDistance(key, squashKey(candidate)); d < bestDistance {
			best, bestDistance = candidate, d
		}
	}
	return best
}

// editDistance is the Levenshtein distance between a and b.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	row := make([]int, len(rb)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		prev := row[0]
		row[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			prev, row[j] = row[j], min(row[j]+1, row[j-1]+1, prev+cost)
		}
	}
	return row[len(rb)]
}

// argumentAliases are the names other tools give an argument, squashed
// (squashKey), each with the names it may stand for here, in order. Read and
// Edit elsewhere take file_path, old_string and new_string, a shell tool cmd
// and cwd: an agent used to them sends them here too.
var argumentAliases = map[string][]string{
	"file":      {"path"},
	"filepath":  {"path"},
	"filename":  {"path"},
	"dir":       {"path", "workingDirectory"},
	"directory": {"path", "workingDirectory"},
	"folder":    {"path"},
	"cwd":       {"workingDirectory"},
	"workdir":   {"workingDirectory"},
	"cmd":       {"command"},
	"oldstring": {"oldText"},
	"newstring": {"newText"},
	"contents":  {"content"},
}

// argumentHints are names only suggested, never renamed: the same word means
// different things here. A regex is grep's pattern but not a glob's or
// ast_grep's, and glob {regex: ".*\\.go$"} run as a glob would find nothing
// and look like an honest answer.
var argumentHints = map[string][]string{
	"regex": {"pattern"},
	"query": {"pattern"},
}

// repairArguments returns the arguments with the known slips fixed, and whether
// anything changed. Arguments it cannot make sense of are returned untouched so
// the SDK reports the original problem.
func repairArguments(raw json.RawMessage, schema *jsonschema.Schema) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw, false
	}
	var value any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return raw, false
	}
	changed := false

	// The whole arguments object, sent as a string.
	if s, ok := value.(string); ok {
		inner, ok := decodeJSONString(s, "object")
		if !ok {
			return raw, false
		}
		value, changed = inner, true
	}

	fixed, c := repairValue(value, schema)
	if !changed && !c {
		return raw, false
	}
	out, err := json.Marshal(fixed)
	if err != nil {
		return raw, false
	}
	return out, true
}

// repairValue walks a decoded value alongside its schema.
func repairValue(value any, schema *jsonschema.Schema) (any, bool) {
	if schema == nil {
		return value, false
	}
	switch v := value.(type) {
	case string:
		if allowsType(schema, "string") {
			return v, false
		}
		if fixed, c := coerceString(v, schema); c {
			return fixed, true
		}
		return wrapInList(v, schema)
	case map[string]any:
		if !allowsType(schema, "object") && allowsType(schema, "array") && schema.Items != nil {
			return wrapInList(v, schema)
		}
		return repairObject(v, schema)
	case []any:
		if schema.Items == nil {
			return v, false
		}
		changed := false
		for i, item := range v {
			if fixed, c := repairValue(item, schema.Items); c {
				v[i], changed = fixed, true
			}
		}
		return v, changed
	case json.Number:
		if allowsType(schema, "number") || allowsType(schema, "integer") {
			return v, false
		}
		if allowsType(schema, "string") {
			return v.String(), true
		}
		return wrapInList(v, schema)
	}
	return value, false
}

// wrapInList reads one value, where the schema asks for a list, as a list of
// that one value, when the value fits the list's items.
func wrapInList(value any, schema *jsonschema.Schema) (any, bool) {
	if !allowsType(schema, "array") || schema.Items == nil {
		return value, false
	}
	item, _ := repairValue(value, schema.Items)
	fits := false
	switch item.(type) {
	case string:
		fits = allowsType(schema.Items, "string")
	case json.Number:
		fits = allowsType(schema.Items, "number") || allowsType(schema.Items, "integer")
	case map[string]any:
		fits = allowsType(schema.Items, "object")
	}
	if !fits {
		return value, false
	}
	return []any{item}, true
}

func repairObject(obj map[string]any, schema *jsonschema.Schema) (any, bool) {
	if len(schema.Properties) == 0 {
		return obj, false
	}
	changed := false

	// Spelling: workspace_id, WorkspaceID and workspace-id all mean workspaceId.
	lookup := make(map[string]string, len(schema.Properties))
	for name := range schema.Properties {
		lookup[squashKey(name)] = name
	}
	for key, val := range obj {
		if _, known := schema.Properties[key]; known {
			continue
		}
		canonical, ok := lookup[squashKey(key)]
		if !ok {
			continue
		}
		if _, taken := obj[canonical]; taken {
			continue
		}
		delete(obj, key)
		obj[canonical] = val
		changed = true
	}
	// Another tool's name for an argument: file_path for path, old_string for
	// oldText. Only where this tool has no argument of that name itself.
	for key, val := range obj {
		if _, known := schema.Properties[key]; known {
			continue
		}
		for _, target := range argumentAliases[squashKey(key)] {
			_, has := schema.Properties[target]
			if _, taken := obj[target]; has && !taken {
				delete(obj, key)
				obj[target] = val
				changed = true
				break
			}
		}
	}

	for key, val := range obj {
		prop, known := schema.Properties[key]
		if !known {
			continue
		}
		if val == nil {
			// null for an optional field that does not accept null means "unset".
			if !allowsType(prop, "null") {
				delete(obj, key)
				changed = true
			}
			continue
		}
		if fixed, c := repairValue(val, prop); c {
			obj[key], changed = fixed, true
		}
	}
	return obj, changed
}

// squashKey makes key spellings comparable.
func squashKey(key string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "", " ", "").Replace(key))
}

// coerceString reads a string as the type the schema asks for.
func coerceString(s string, schema *jsonschema.Schema) (any, bool) {
	t := strings.TrimSpace(s)
	switch {
	case allowsType(schema, "array") && (strings.HasPrefix(t, "[") || strings.HasPrefix(t, "\"")):
		if inner, ok := decodeJSONString(t, "array"); ok {
			fixed, _ := repairValue(inner, schema)
			return fixed, true
		}
	case allowsType(schema, "object") && (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "\"")):
		if inner, ok := decodeJSONString(t, "object"); ok {
			fixed, _ := repairValue(inner, schema)
			return fixed, true
		}
	case allowsType(schema, "integer"):
		if n, err := strconv.ParseInt(t, 10, 64); err == nil {
			return json.Number(strconv.FormatInt(n, 10)), true
		}
	case allowsType(schema, "number"):
		if f, err := strconv.ParseFloat(t, 64); err == nil {
			return json.Number(strconv.FormatFloat(f, 'f', -1, 64)), true
		}
	case allowsType(schema, "boolean"):
		switch strings.ToLower(t) {
		case "true", "yes", "1":
			return true, true
		case "false", "no", "0":
			return false, true
		}
	}
	if allowsType(schema, "null") && strings.EqualFold(t, "null") {
		return nil, true
	}
	return s, false
}

// decodeJSONString parses s as JSON and returns it only if it has the wanted
// top-level kind ("object" or "array"). A string that was escaped twice is
// unwrapped once more.
func decodeJSONString(s, kind string) (any, bool) {
	for attempt := 0; attempt < 2; attempt++ {
		var value any
		dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(s)))
		dec.UseNumber()
		if err := dec.Decode(&value); err != nil || dec.More() {
			return nil, false
		}
		switch typed := value.(type) {
		case map[string]any:
			return typed, kind == "object"
		case []any:
			return typed, kind == "array"
		case string:
			s = typed
		default:
			return nil, false
		}
	}
	return nil, false
}

// allowsType reports whether the schema admits the JSON type.
func allowsType(schema *jsonschema.Schema, typ string) bool {
	if schema == nil {
		return false
	}
	if schema.Type == typ {
		return true
	}
	for _, t := range schema.Types {
		if t == typ {
			return true
		}
	}
	return false
}
