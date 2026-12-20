"use strict";
// mcp-coder chat page: the conversation with the agent, the TODO list you
// share with it, and the folders it may open. One file, no dependencies; the
// server answers a long poll with everything that changed.
(function () {
  const $ = (id) => document.getElementById(id);
  const make = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  };
  const logEl = $("log"), scrollEl = $("scroll"), input = $("input"), sendBtn = $("send");
  const store = {
    get: (k, d) => { try { const v = localStorage.getItem("mcp-chat." + k); return v == null ? d : JSON.parse(v); } catch (e) { return d; } },
    set: (k, v) => { try { localStorage.setItem("mcp-chat." + k, JSON.stringify(v)); } catch (e) { /* private mode */ } },
  };
  const state = {
    epoch: "", v: -1, lastId: 0, oldestId: 0, ready: false, reading: false, skew: 0, heardAt: 0, lostAt: 0,
    marks: { delivered: 0, seen: 0, read: 0 }, msgs: new Map(), activity: null, ackedBy: {},
    todos: [], todoKey: "", roots: [], rootKey: "", editing: false, quote: "", remote: false, code: false,
    agents: [], agentKey: "", to: "", attachments: [], tab: store.get("tab", "main"), teamSeen: store.get("teamSeen", 0),
    collapsed: store.get("collapsed", { done: true }), unseenBelow: 0, flash: new Set(), open: new Set(), openItems: new Set(),
  };
  const baseTitle = document.title;

  // ---- Markdown: everything is escaped first, then a small set of tags is added.
  const esc = (s) => s.replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  // Finished HTML (a code span, a link) waits in a list behind a token, so no
  // later rule rewrites it: emphasis inside an href broke the link. The token
  // is a number between NULs, and a NUL in the text becomes U+FFFD, so a
  // message cannot forge one.
  function marks(s) {
    s = s.replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>").replace(/__([^_\n]+)__/g, "<strong>$1</strong>");
    s = s.replace(/(^|[^*\w])\*([^*\s][^*\n]*?)\*(?![*\w])/g, "$1<em>$2</em>").replace(/(^|[^_\w])_([^_\s][^_\n]*?)_(?![_\w])/g, "$1<em>$2</em>");
    return s.replace(/~~([^~\n]+)~~/g, "<del>$1</del>");
  }
  function inline(text) {
    const held = [];
    const hold = (html) => { held.push(html); return "\u0000" + (held.length - 1) + "\u0000"; };
    const link = (u, t) => hold('<a href="' + u + '" target="_blank" rel="noopener noreferrer">' + t + "</a>");
    let s = text.replace(/\u0000/g, "\uFFFD");
    s = s.replace(/`([^`\n]+)`/g, (m, c) => hold("<code>" + esc(c) + "</code>"));
    s = esc(s);
    // The link text holds no "[", or a long run of them is tried from every
    // start to the end of the line.
    s = s.replace(/\[([^[\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g, (m, t, u) => link(u, marks(t)));
    s = s.replace(/(^|[\s(])(https?:\/\/[^\s<)]+[^\s<).,;:!?])/g, (m, p, u) => p + link(u, u));
    const restore = (h) => h.replace(/\u0000(\d+)\u0000/g, (m, i) => restore(held[+i]));
    return restore(marks(s));
  }
  const isRule = (l) => /^\s{0,3}([-*_])(\s*\1){2,}\s*$/.test(l);
  const isTableSep = (l) => /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/.test(l) && l.includes("-");
  const listItem = /^(\s*)([-*+]|\d+[.)])\s+(.*)$/;
  const blockStart = /^\s*(```|~~~|#{1,6}\s|>|[-*+]\s|\d+[.)]\s)/;
  function md(src, depth = 0) {
    const lines = src.replace(/\r\n?/g, "\n").split("\n");
    let html = "", i = 0;
    while (i < lines.length) {
      const line = lines[i];
      let m = line.match(/^\s*(```|~~~)/);
      if (m) {
        const fence = m[1], buf = [];
        for (i++; i < lines.length && !lines[i].trim().startsWith(fence); i++) buf.push(lines[i]);
        i++;
        html += "<pre><code>" + esc(buf.join("\n")) + "</code></pre>";
        continue;
      }
      if (!line.trim()) { i++; continue; }
      if ((m = line.match(/^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$/))) {
        const level = Math.min(m[1].length + 2, 6);
        html += "<h" + level + ">" + inline(m[2]) + "</h" + level + ">";
        i++;
        continue;
      }
      if (isRule(line)) { html += "<hr>"; i++; continue; }
      if (line.includes("|") && i + 1 < lines.length && isTableSep(lines[i + 1])) {
        const cells = (l) => l.trim().replace(/^\|/, "").replace(/\|$/, "").split("|").map((c) => c.trim());
        const head = cells(line), rows = [];
        for (i += 2; i < lines.length && lines[i].includes("|") && lines[i].trim(); i++) rows.push(cells(lines[i]));
        html += '<div class="table"><table><thead><tr>' + head.map((c) => "<th>" + inline(c) + "</th>").join("") +
          "</tr></thead><tbody>" + rows.map((r) => "<tr>" + r.map((c) => "<td>" + inline(c) + "</td>").join("") + "</tr>").join("") +
          "</tbody></table></div>";
        continue;
      }
      if (/^\s*>/.test(line)) {
        const buf = [];
        for (; i < lines.length && /^\s*>/.test(lines[i]); i++) buf.push(lines[i].replace(/^\s*>\s?/, ""));
        // Eight levels show as quotes and deeper ">" stay in the text, so a
        // quote nested thousands deep cannot overflow the stack.
        html += "<blockquote>" + (depth < 7 ? md(buf.join("\n"), depth + 1) : "<p>" + buf.map(inline).join("<br>") + "</p>") + "</blockquote>";
        continue;
      }
      if ((m = line.match(listItem))) {
        const ordered = /\d/.test(m[2]), items = [];
        while (i < lines.length) {
          const item = lines[i].match(listItem);
          if (item) { items.push(item[3]); i++; continue; }
          if (items.length && /^\s{2,}\S/.test(lines[i])) { items[items.length - 1] += "\n" + lines[i].trim(); i++; continue; }
          break;
        }
        const tag = ordered ? "ol" : "ul";
        html += "<" + tag + ">" + items.map((t) => "<li>" + inline(t.replace(/^\[ \]\s/, "☐ ").replace(/^\[[xX]\]\s/, "☑ ")).replace(/\n/g, "<br>") + "</li>").join("") + "</" + tag + ">";
        continue;
      }
      const buf = [line];
      for (i++; i < lines.length && lines[i].trim() && !blockStart.test(lines[i]) && !isRule(lines[i]); i++) buf.push(lines[i]);
      html += "<p>" + buf.map(inline).join("<br>") + "</p>";
    }
    return html;
  }

  // ---- Small helpers
  const pad = (n) => String(n).padStart(2, "0");
  const now = () => Date.now() + state.skew;
  // The time the chips are drawn at: now, or while the server is out of
  // reach the time of its last answer. Ticking on from that answer turned
  // every agent "idle" while the page heard nothing (TODO #587).
  const shownAt = () => state.lostAt || now();
  function clock(iso) { const d = new Date(iso); return pad(d.getHours()) + ":" + pad(d.getMinutes()); }
  // The day bar's words (TODO #373): short enough for a phone, so the names of
  // who signed off go in its title (their chips say "off" too); "everyone is
  // off" once the lead is off as well (TODO #442, #445).
  function dayLine(day, lead) {
    const off = day.signedOff || [], on = day.stillOn || [], parts = [];
    if (day.stopped) {
      parts.push("Stopped " + clock(day.stopped));
      if (on.length) parts.push("still on: " + on.join(", ") + (off.length ? " · " + off.length + " off" : ""));
      else parts.push(lead && !off.includes(lead) ? "everyone but the lead is off" : "everyone is off");
    } else {
      parts.push(off.length + " signed off, taken back with join any");
    }
    if (day.handoff) parts.push("hand-off " + clock(day.handoffAt));
    return { text: parts.join(" · "), title: off.length ? "Signed off: " + off.join(", ") : "" };
  }
  function dayLabel(iso) {
    const d = new Date(iso), today = new Date(now());
    const y = new Date(today); y.setDate(today.getDate() - 1);
    if (d.toDateString() === today.toDateString()) return "Today";
    if (d.toDateString() === y.toDateString()) return "Yesterday";
    return d.toLocaleDateString(undefined, { weekday: "short", month: "short", day: "numeric", year: d.getFullYear() === today.getFullYear() ? undefined : "numeric" });
  }
  function ago(ms) {
    const s = Math.max(0, Math.round(ms / 1000));
    if (s < 60) return s + "s";
    if (s < 3600) return Math.floor(s / 60) + "m " + pad(s % 60) + "s";
    if (s < 86400) return Math.floor(s / 3600) + "h " + pad(Math.floor(s % 3600 / 60)) + "m";
    return Math.floor(s / 86400) + "d";
  }
  // A memory size at a glance: 812 MB, 3.4 GB.
  function size(bytes) {
    return bytes >= 1 << 30 ? (bytes / (1 << 30)).toFixed(1) + " GB" : Math.max(1, Math.round(bytes / (1 << 20))) + " MB";
  }
  // A job's chip on the activity line (TODO #75): its id, the slot it holds
  // (heavy #59), the memory its processes hold now, and for how long it ran.
  function jobLabel(j) {
    const parts = [j.jobId];
    if (j.class) parts.push(j.class + (j.item ? " " + j.item : ""));
    if (j.memoryBytes) parts.push(size(j.memoryBytes));
    parts.push(ago(j.elapsedMs));
    return parts.join(" ");
  }
  // The tunnel's chip while a try at it failed (TODO #189): the next try and
  // in how long, or the one running; what the last one said in its title.
  function tunnelChip(t, at) {
    const next = t.next ? Date.parse(t.next) - at : 0;
    return {
      text: "tunnel try " + t.try + (next > 0 ? " in " + ago(next) : " running"),
      title: (t.why ? "last try: " + t.why + "\n" : "") + "the server serves locally meanwhile",
    };
  }
  // The points of a sparkline of free memory: x across width, y down from
  // the top at all memory free to the bottom at none.
  function sparkPoints(values, total, width, height) {
    if (!values || !values.length || !total) return "";
    const step = values.length > 1 ? width / (values.length - 1) : 0;
    return values.map((v, i) => (i * step).toFixed(1) + "," + (height - Math.min(1, Math.max(0, v / total)) * height).toFixed(1)).join(" ");
  }
  // What an agent is doing, for the Agents tab: its call in flight and for
  // how long, or how long it has been idle. "last call 3m 36s ago" read like
  // a final call, and an agent inside a long command looked gone.
  function agentState(agent, working, at) {
    const call = working.find((w) => w.agent === agent.name);
    if (call) {
      const waiting = call.tool === "chat" && /waiting/.test(call.summary || "");
      return (waiting ? "waiting for messages" : "running " + call.tool) + " · " + ago(at - Date.parse(call.started));
    }
    return agent.seen ? "idle for " + ago(at - Date.parse(agent.seen)) : "no call since the server started";
  }
  // A time for the strip, in one unit: 12s, 3m, 2h, 4d.
  function short(ms) {
    const s = Math.max(0, Math.round(ms / 1000));
    if (s < 60) return s + "s";
    if (s < 3600) return Math.floor(s / 60) + "m";
    if (s < 86400) return Math.floor(s / 3600) + "h";
    return Math.floor(s / 86400) + "d";
  }
  // The strip under the header, a chip per agent and its state in a word or
  // two: the busy first (the longest at it first), then the waiting, then
  // the free, then the idle (the latest first), then who signed off for the
  // day, and an agent with no name after the named.
  function chipsOf(agents, working, at, waits, frees, off) {
    const rank = { running: 0, waiting: 1, free: 2, idle: 3, off: 4, none: 5 };
    const of = (name, call, seen, nameless) => {
      // Signed off for the day (TODO #373): no idle timer, it is not coming
      // back today (TODO #443).
      if ((off || []).includes(name))
        return { name, nameless, state: "off", since: 0, label: "off", title: name + " signed off for today: taken back with join any" };
      // On a long run of its own, in a wait or idle: give it a side item
      // (TODO #151).
      const w = (waits || []).find((x) => x.agent === name);
      if (w) {
        const run = short(at - Date.parse(w.since));
        return { name, nameless, state: "waiting", since: Date.parse(w.since),
          label: "waits on " + w.on + " " + run,
          title: name + " waits on " + w.on + " (" + (w.queued ? "queued " : "") + run + ", " + w.doing + "): give it a side item" };
      }
      // No item in work and no run of its own, or it said so (TODO #422).
      const f = (frees || []).find((x) => x.agent === name);
      if (f) {
        const free = short(at - Date.parse(f.since));
        return { name, nameless, state: "free", since: Date.parse(f.since), label: "free " + free,
          title: name + (f.said ? " said it is free" : " has no item in work and no run of its own") + " · " + ago(at - Date.parse(f.since)) + ": give it an item" };
      }
      if (call) {
        const waiting = call.tool === "chat" && /waiting/.test(call.summary || "");
        const took = at - Date.parse(call.started);
        return { name, nameless, state: waiting ? "waiting" : "running", since: Date.parse(call.started),
          label: waiting ? "waiting" : "running " + call.tool + " " + short(took),
          title: name + (waiting ? " is waiting for messages" : " is running " + call.tool + (call.summary ? " · " + call.summary : "")) + " · " + ago(took) };
      }
      if (seen) return { name, nameless, state: "idle", since: -Date.parse(seen), label: "idle " + short(at - Date.parse(seen)), title: name + " is idle for " + ago(at - Date.parse(seen)) };
      return { name, nameless, state: "none", since: 0, label: "no calls yet", title: name + " has made no call since the server started" };
    };
    const chips = agents.map((a) => of(a.name, working.find((w) => w.agent === a.name), a.seen, false));
    for (const w of working) {
      const name = w.agent || "Agent";
      if (!chips.some((c) => c.name === name)) chips.push(of(name, w, "", true));
    }
    return chips.sort((x, y) => rank[x.state] - rank[y.state] || x.nameless - y.nameless || x.since - y.since);
  }
  // The agents' chips in the order shown (TODO #867): the ranked one, or
  // while the strip is pointed at or holds the focus the one already shown
  // (new agents at its end, gone ones out), so nothing moves under the mouse.
  function chipOrder(ranked, shown, keep) {
    if (!keep || !shown || !shown.length) return ranked;
    const live = new Set(ranked);
    const out = shown.filter((n) => live.has(n));
    for (const n of ranked) if (!out.includes(n)) out.push(n);
    return out;
  }
  // The folded agents' line (TODO #867): how many, and how many in each state.
  function agentsSummary(chips) {
    const words = { running: "running", waiting: "waiting", free: "free", idle: "idle", off: "off", none: "no calls yet" };
    const counts = {};
    for (const c of chips) counts[c.state] = (counts[c.state] || 0) + 1;
    const parts = Object.keys(words).filter((k) => counts[k]).map((k) => counts[k] + " " + words[k]);
    return chips.length + (chips.length === 1 ? " agent" : " agents") + (parts.length ? ": " + parts.join(", ") : "");
  }
  // The machine's tooltip (TODO #867): the memory line, the disks, and every
  // build folder over 256 MB under the open workspaces (cargo's target/,
  // CMake's and Go's build/), the biggest first, with their total.
  function machineTitle(m) {
    const lines = [];
    if (m.board) lines.push(m.board);
    if (m.lanes) lines.push("Lanes: " + m.lanes);
    const disks = (m.disks || []).map((d) => d.name + " " + d.freeGb + " of " + d.sizeGb + " GB free").join(", ");
    if (disks) lines.push(disks);
    const t = m.targets || [];
    if (t.length) {
      const total = t.reduce((sum, x) => sum + x.sizeGb, 0);
      lines.push("Build folders: " + total.toFixed(1) + " GB in " + t.length);
      for (const x of t) lines.push("  " + x.worktree + "/" + (x.folder || "target") + " " + x.sizeGb + " GB" + (x.done ? " (branch in main: delete it?)" : ""));
    }
    return lines.join("\n");
  }
  // The Now column (TODO #1002, Mike #31816): the machine, one row per lane,
  // the queue in one line, the trains and the agents, each fact once, and
  // the one line a phone or a narrow window shows for all of it. Words only:
  // the page sets them with textContent (Iris #31880). The lanes are merge,
  // build A and build B (Zeus #31883), quiet and light as they run; a slot
  // names its lane once the server says it (TODO #1003), and until then a
  // heavy for the merge is the merge lane and the others take A, then B.
  const lanesShown = ["merge", "build A", "build B"];
  const laneRank = (l) => { const i = [...lanesShown, "build", "quiet", "light"].indexOf(l); return i < 0 ? 9 : i; };
  const itemOf = (s) => !s.item || s.item === "merge" ? "" : "#" + String(s.item).replace(/^#/, "");
  const gb = (mb) => (mb / 1024).toFixed(1);
  // An agent's row in the Now column says what it is on (TODO #1203, d6): 'lead', its item ('#984'), '#988
  // queued' while its slot waits, 'signed off'; else its state in a word ('idle 4m'). The tooltip keeps it all.
  function agentWord(c, a) {
    const ag = (state.agents || []).find((x) => x.name === c.name) || {};
    if (c.state === "off") return "signed off";
    if (ag.lead) return "lead";
    const item = ag.item ? String(ag.item) : "";
    const w = ((a && a.waiting) || []).find((x) => x.agent === c.name);
    if (w && w.queued) return (item ? item + " " : "") + "queued";
    if (item) return item;
    return c.label;
  }
  function nowOf(a, chips, at) {
    const m = (a && a.machine) || null, slots = (m && m.slots) || [], trains = (m && m.trains) || [];
    const out = { machine: null, lanes: [], busy: 0, waiting: "", waitingTitle: "", queue: [], trains: [], agents: [], jobs: [], warn: [], line: "", lineTitle: "" };
    if (m) {
      const free = m.freeMb && m.freeMb.length ? m.freeMb[m.freeMb.length - 1] : m.totalMb;
      const used = m.usedMb != null ? m.usedMb : m.totalMb - free;
      out.machine = {
        cpu: m.cpu != null ? Math.round(m.cpu) : null,
        ram: m.totalMb ? Math.round((used * 100) / m.totalMb) : 0,
        ramText: gb(used) + "/" + gb(m.totalMb) + " GB",
      };
      if (m.held) out.warn.push({ key: "held", text: m.held, title: "" });
      for (const u of m.unclaimed || []) {
        out.warn.push({ key: "pid:" + u.pid, text: "unclaimed PID " + u.pid + " " + short(at - Date.parse(u.since)), title: u.command + (u.worktree ? " · " + u.worktree : "") });
      }
    }
    if (a && a.tunnel) out.warn.push({ key: "tunnel", ...tunnelChip(a.tunnel, at) });
    const checking = (t) => t.train && /check|run|merg/.test(t.state || "");
    // The train a merge slot runs (TODO #1220): by its job (the slot's job_N, or slot_N while it waits), else by the worktree under the repo's
    // -wt folder; never just the newest train (one counter across repositories: Calx's 131 queued while kiri's
    // 130 checks).
    const trainOf = (s) => trains.find((t) => t.train && t.job && (t.job === "slot_" + s.id || (s.jobId && t.job === s.jobId))) ||
      trains.find((t) => checking(t) && !t.job && s.worktree && s.worktree.startsWith(t.repo + "-wt/"));
    const granted = slots.filter((s) => s.state === "granted").sort((x, y) => Date.parse(x.since) - Date.parse(y.since));
    // One merge lane per repository (TODO #1287): every running check's train, each by its own slot.
    const mergeSlots = granted.filter((s) => s.lane === "merge" || (!s.lane && s.class === "heavy" && s.item === "merge"));
    const runningTrains = mergeSlots.map(trainOf).filter(Boolean);
    if (!runningTrains.length) { const t = trains.find(checking); if (t) runningTrains.push(t); }
    const builds = ["build A", "build B"];
    for (const s of granted) {
      let lane = s.lane || (s.class === "heavy" ? (s.item === "merge" ? "merge" : "") : s.class);
      if (!lane) lane = builds.find((b) => !out.lanes.some((r) => r.lane === b)) || "build";
      const t = lane === "merge" ? trainOf(s) : null;
      out.lanes.push({
        key: "slot:" + s.id, lane, busy: true,
        who: t ? t.repo + " · train " + t.train : (s.agent || "") + (itemOf(s) ? " " + itemOf(s) : ""),
        tag: (t ? t.state + " " : "") + short(at - Date.parse(s.since)),
        // The command only once the server says it redacted it (TODO #1003,
        // Iris #31881): until then the worktree alone.
        sub: [t ? (t.merged != null ? t.merged : (t.readies || []).length) + " READY" : "", t ? s.agent : "", s.worktree, s.commandRedacted ? s.command : ""].filter(Boolean).join(" · "),
        title: "slot_" + s.id + " " + s.class + (s.jobId ? " · " + s.jobId : ""),
      });
    }
    out.busy = out.lanes.filter((r) => lanesShown.includes(r.lane) || r.lane === "build").length;
    for (const l of lanesShown) {
      if (!out.lanes.some((r) => r.lane === l || (r.lane === "build" && l !== "merge"))) out.lanes.push({ key: "lane:" + l, lane: l, busy: false, who: "free", tag: "", sub: "", title: "" });
    }
    out.lanes.sort((x, y) => laneRank(x.lane) - laneRank(y.lane));
    const queued = slots.filter((s) => s.state === "queued").sort((x, y) => Date.parse(x.since) - Date.parse(y.since));
    const groups = new Map();
    for (const s of queued) {
      const g = s.class === "heavy" ? (s.lane === "merge" || s.item === "merge" ? "merge" : "build") : s.class;
      if (!groups.has(g)) groups.set(g, []);
      groups.get(g).push(s);
    }
    out.waiting = [...groups].map(([g, list]) => {
      const names = list.slice(0, 2).map((s) => s.agent + (itemOf(s) ? " " + itemOf(s) : ""));
      if (list.length > 2) names.push("+" + (list.length - 2));
      return g + " " + list.length + " (" + names.join(", ") + ")" + (list[0].expect ? " " + list[0].expect : "");
    }).join(" · ");
    out.waitingTitle = queued.map((s) => "slot_" + s.id + " " + s.class + " " + s.agent + (itemOf(s) ? " " + itemOf(s) : "") + " " + short(at - Date.parse(s.since)) + (s.why ? ": " + s.why : "")).join("\n");
    // Each waiting run as a row (TODO #1203, d8: nothing only on hover): who · item, the lane, how long, its
    // place and estimate; first in line first.
    out.queue = queued.map((s, i) => ({
      key: "queued:" + s.id,
      who: (s.agent || "") + (itemOf(s) ? " " + itemOf(s) : ""),
      tag: short(at - Date.parse(s.since)),
      sub: [s.class === "heavy" ? (s.lane === "merge" || s.item === "merge" ? "merge" : "build") : s.class, i === 0 ? "next" : "#" + (i + 1) + " in line", s.expect && !/no estimate/.test(s.expect) ? s.expect : ""].filter(Boolean).join(" · "),
      title: "slot_" + s.id + (s.why ? ": " + s.why : ""),
    }));
    for (const t of trains) {
      const n = (t.readies || []).length;
      out.trains.push({
        key: "train:" + t.repo + ":" + (t.train || "queued"), name: t.train ? "train " + t.train : t.repo,
        text: (t.train ? t.repo + " · " : "") + n + " READY", tag: t.train ? t.state || "" : "queued",
        bad: /fail|return/.test(t.state || ""), sub: t.reason || (t.main ? "main " + t.main : ""),
        title: [t.repo + ": " + n + " READY" + (t.train ? " · train " + t.train + " " + t.state : ""), ...(t.readies || [])].join("\n"),
      });
    }
    for (const j of (a && a.jobs) || []) {
      if (j.class) continue; // a slot's job is its lane's row
      out.jobs.push({ key: "job:" + j.jobId, text: jobLabel(j), title: [j.command, j.owner, j.folder].filter(Boolean).join(" · ") });
    }
    out.agents = chips.map((c) => ({ name: c.name, state: c.state, what: agentWord(c, a), title: c.title, nameless: c.nameless }));
    // The one line: what failed first, then what runs, what waits, the train
    // checking, the CPU (or the memory, until the server sends the CPU).
    const failed = out.trains.find((t) => t.bad);
    const parts = [];
    if (failed) parts.push(failed.name + " " + failed.tag);
    if (out.warn.some((w) => w.key === "held")) parts.push("held");
    if (m) {
      parts.push(granted.length + " running");
      if (queued.length) parts.push(queued.length + " queued");
      for (const t of runningTrains) parts.push("train " + t.train + " " + t.state);
      parts.push(out.machine.cpu != null ? "CPU " + out.machine.cpu + "%" : "RAM " + out.machine.ram + "%");
    } else if (chips.length) parts.push(agentsSummary(chips));
    out.line = parts.join(" · ");
    out.lineTitle = "What the machine is doing: " + (out.line || "nothing yet") + ". Opens the details.";
    return out;
  }
  let toastTimer = 0;
  function toast(text) {
    const t = $("toast");
    t.textContent = text;
    t.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { t.hidden = true; }, 3500);
    say(text);
  }
  // What a screen reader is told: a toast, or a change in who is working.
  // Emptied first, so the same words said again are heard again.
  function say(text) {
    const s = $("status");
    s.textContent = "";
    requestAnimationFrame(() => { s.textContent = text; });
  }
  // The log is a live region: laid out again whole, it would be read out
  // whole, so it is quiet while that happens.
  function quietly(fn) {
    logEl.setAttribute("aria-live", "off");
    try { fn(); } finally { setTimeout(() => logEl.removeAttribute("aria-live"), 0); }
  }
  async function copy(text) {
    try { await navigator.clipboard.writeText(text); toast("Copied"); } catch (e) { toast("Copy failed: " + e.message); }
  }
  function post(path, body) {
    return fetch(path, { method: "POST", headers: { "Content-Type": "application/json", "X-Chat": "1" }, body: JSON.stringify(body) });
  }
  async function api(path, body) {
    const r = await post(path, body);
    if (r.status === 401 && state.remote) showSignIn();
    if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
    return r.json();
  }
  // Each named agent keeps one colour: by the order agents joined, from hues
  // far apart (blue is the user's), and from its name for one no longer here.
  // They are OKLCH hues: the stylesheet sets one lightness for them all. The
  // first five are Nocturne's red, green, magenta, cyan and yellow, the rest
  // fall between them.
  const hues = [26, 158, 303, 210, 82, 340, 52, 185, 280, 120];
  function hue(name) {
    const order = [...state.agents].sort((a, b) => Date.parse(a.joined) - Date.parse(b.joined));
    const i = order.findIndex((a) => a.name.toLowerCase() === name.toLowerCase());
    if (i >= 0) return hues[i % hues.length];
    let h = 0;
    for (const c of name.toLowerCase()) h = (h * 31 + c.codePointAt(0)) >>> 0;
    return hues[h % hues.length];
  }
  function tint(el, name) {
    // The hue is the agent's; the stylesheet picks the lightness per theme.
    if (name) { el.style.setProperty("--who-h", String(hue(name))); el.classList.add("tinted"); }
    return el;
  }
  const agentLabel = (m) => m.from === "user" ? "You" : (m.agent || "Agent");
  const toLabel = (to) => to === "all" ? "everyone" : to;
  // With agents in the room the chat has two tabs: the user's conversation
  // (with the lead, and every notice), and what the agents say to each other.
  const rooms = () => state.agents.length > 0;
  const leadName = () => (state.agents.find((a) => a.lead) || {}).name || "";
  const tabOf = (m) => !m.kind && m.from === "agent" && m.to ? "team" : "main";
  function shows(m, tab) {
    if (!rooms()) return true;
    if (tabOf(m) === tab) return true;
    // The user's word to the team (all, or an agent past the lead) shows there too.
    return tab === "team" && m.from === "user" && !m.kind && !!m.to && m.to !== leadName();
  }
  const visible = (m) => shows(m, state.tab);
  const readUpTo = (m) => tabOf(m) === "team" ? state.teamSeen : state.marks.read;
  // A message of the user's reached an agent it is for (or one acknowledged
  // it): up to the cursor, or on its own past one still waiting.
  const wasDelivered = (m) => m.id <= state.marks.delivered || (state.marks.reached || []).includes(m.id);
  const wasSeen = (m) => m.id <= state.marks.seen || (state.marks.acked || []).includes(m.id);

  // ---- Notices: a TODO change, read for its one line. It is told as
  // lines, "Marked TODO #82 in work: its text", "Noted on TODO #82: " and the
  // note's lines after it, "Gave TODO #82 to Demeter: its text"; the line
  // says what was done to which item, and the item's text (or the note's
  // first line, for a note alone). "Rewrote the note on" is a note rewritten
  // whole, "The note on" the note told to the item's new owner.
  const noticeLine = /^(Added|Marked|Noted on|Cleared the note on|Rewrote the note on|The note on|Gave|Took|Changed|Deleted) TODO #(\d+)(.*)$|^TODO #(\d+) (came from message #(\d+)|no longer names a message)/;
  const noteVerbs = new Set(["Noted on", "Rewrote the note on", "The note on"]);
  function noticeOf(text) {
    const out = { id: 0, what: [], title: "", from: 0 };
    let note = "";
    for (const line of text.split("\n")) {
      const m = line.match(noticeLine);
      if (!m) continue;
      if (m[4]) {
        out.id = out.id || +m[4];
        if (m[6]) out.from = +m[6];
        continue;
      }
      const verb = m[1], first = !out.what.length;
      out.id = out.id || +m[2];
      const it = first ? "#" + m[2] : "it";
      const colon = m[3].indexOf(": ");
      const head = colon >= 0 ? m[3].slice(0, colon) : m[3], said = colon >= 0 ? m[3].slice(colon + 2) : "";
      out.what.push({
        Added: "added " + it,
        Marked: "marked " + it + head,
        "Noted on": first ? "noted on " + it : "noted",
        "Cleared the note on": first ? "cleared the note on " + it : "cleared its note",
        "Rewrote the note on": first ? "rewrote the note on " + it : "rewrote its note",
        "The note on": first ? "sent the note on " + it : "sent its note",
        Gave: "gave " + it + head,
        Took: "took " + it + head,
        Changed: "changed " + it,
        Deleted: "deleted " + it,
      }[verb]);
      if (noteVerbs.has(verb)) note = note || said;
      else if (!out.title) out.title = said;
    }
    out.title = out.title || note;
    return out;
  }

  // A room's event in a few words, for the line of a fold of them (TODO
  // #1002): "Hermes heavy #51 started", "Apollo light #59 free", "READY R180
  // Leto", or its first words. The Now column says what runs now, so these
  // are history, folded.
  function eventShort(text) {
    const t = text.replace(/^\[room\] /, "");
    let m = t.match(/^(\S+?)(?:'s)? (heavy|light|quiet) slot #(\d+)/);
    if (m) {
      const slot = m[1] + " " + m[2] + " #" + m[3];
      if (/ is free: /.test(t)) {
        const end = t.match(/ is free: \S+ (exited \d+|killed)/);
        return slot + " free" + (end && end[1] !== "exited 0" ? " (" + end[1] + ")" : "");
      }
      const what = ["is next", "was given up", "failed to start", "started"].find((w) => t.includes(w));
      return what ? slot + " " + what : slot;
    }
    m = t.match(/^READY (R\d+) \S+ \S+ \(TODO #\d+, ([^)]+)\)/);
    if (m) return "READY " + m[1] + " " + m[2];
    m = t.match(/^(\S+) (joined the chat|is back|signed off)/);
    if (m) return m[1] + " " + m[2].replace("joined the chat", "joined");
    const first = t.split("\n")[0];
    return first.length > 48 ? first.slice(0, 47) + "…" : first;
  }

  // ---- Messages
  const longLines = 8, longChars = 1200;
  const sameGroup = (a, b) => a && b && !a.kind && !b.kind && a.from === b.from &&
    (a.agent || "") === (b.agent || "") && (a.to || "") === (b.to || "") &&
    Date.parse(b.at) - Date.parse(a.at) < 5 * 60 * 1000;
  // Who acknowledged a message (TODO #865): each agent acks each message by its id.
  const ackedBy = (m) => state.ackedBy[m.id] || [];
  function ticks(m) {
    const span = make("span", "ticks");
    const by = ackedBy(m);
    // In words, as the mock's '22:41 · seen' (TODO #1203)
    // 'seen' once every addressee acked it (Leto a2): the lead (or the one named), or every agent for 'all'.
    // For 'all', the agents in the room now: one signed off for the day never acks (Leto n2).
    const off = (state.day && state.day.signedOff) || [];
    const to = m.to === "all" ? state.agents.map((a) => a.name).filter((n) => !off.includes(n)) : [m.to || leadName()].filter(Boolean);
    const all = to.length > 0 && to.every((n) => by.includes(n));
    if (by.length && (all || !to.length)) { span.textContent = "seen"; span.classList.add("seen"); span.title = "Acknowledged by " + by.join(", "); }
    else if (by.length) { span.textContent = "seen by " + by.filter((n) => to.includes(n)).length + " of " + to.length; span.title = "Acknowledged by " + by.join(", "); }
    else if (wasSeen(m)) { span.textContent = "seen"; span.classList.add("seen"); span.title = "Seen: the agent acknowledged it"; }
    else if (wasDelivered(m)) { span.textContent = "delivered"; span.title = "Delivered on a tool reply"; }
    else { span.textContent = "sending…"; span.classList.add("wait"); span.title = "Waiting for the agent's next call"; }
    return span;
  }
  function renderNote(m) {
    const n = make("div", "note");
    n.dataset.id = m.id;
    n.tabIndex = -1;
    if (m.kind === "room") {
      // An agent joined, the lead changed: news about the room.
      n.classList.add("room");
      n.dataset.key = "n" + m.id;
      n.dataset.short = eventShort(m.text);
      n.append(m.text);
      n.title = new Date(m.at).toLocaleString();
      return n;
    }
    // One quiet line: who did what to which item, and the item's text; a
    // click (or Enter) opens the whole notice below it.
    const sum = noticeOf(m.text), id = m.ref || sum.id;
    const item = state.todos.find((t) => t.id === id);
    const title = sum.title || (item ? item.text : "");
    n.classList.add("todo");
    n.dataset.key = "n" + m.id;
    n.dataset.ref = id;
    n.dataset.who = agentLabel(m);
    // The fold's word for it: "added", "marked in work", "noted", "gave to Athena", "note"
    n.dataset.verb = (sum.what[0] || "").replace(/ #\d+/, "").replace(/^(sent|rewrote|cleared) the note on$/, "note").replace(/ on$/, "");
    const head = make("button", "note-head");
    head.type = "button";
    head.setAttribute("aria-expanded", "false");
    head.title = new Date(m.at).toLocaleString();
    const who = tint(make("b", "note-who" + (m.agent ? " named" : ""), agentLabel(m)), m.agent);
    head.append(who, make("span", "note-what", " " + (sum.what.join(", ") || m.text.split("\n")[0])), make("span", "note-title", title ? ": " + title : ""));
    const body = make("div", "note-body");
    body.hidden = true;
    body.append(make("div", "note-text", m.text));
    if (id) {
      const show = make("button", "from-link", "Show #" + id + " on the TODO list");
      show.type = "button";
      show.onclick = () => showTodo(id);
      body.append(show);
    }
    head.onclick = () => setOpen(n, body.hidden);
    n.onclick = (e) => { if (e.target === n) head.click(); };
    n.append(head, body);
    if (state.open.has(n.dataset.key)) setOpen(n, true);
    return n;
  }
  // A notice, or a fold of them, opened or closed; kept so through a new
  // layout of the log.
  function setOpen(el, open) {
    const head = el.querySelector(":scope > .note-head"), body = el.querySelector(":scope > .note-body");
    body.hidden = !open;
    head.setAttribute("aria-expanded", String(open));
    el.classList.toggle("open", open);
    // A fold is known by every notice in it, so it stays open as it grows
    // either way (older messages loaded above it, a new notice below).
    const keys = el.classList.contains("fold") ? [...body.children].map((n) => "f" + n.dataset.id) : [el.dataset.key];
    for (const k of keys) {
      if (open) state.open.add(k);
      else state.open.delete(k);
    }
  }
  // Three TODO notices or more in a row fold into one line that opens:
  // agents file and mark items in bursts, and their notices pushed the talk
  // off the screen. A notice after a fold joins it. The room's events (slots
  // started and freed, READYs, joins) fold the same way, on their own
  // (TODO #1002): they outnumbered the talk.
  // Job events and TODO changes fold together (TODO #1203, d1): a run of two or more is one quiet row.
  const foldKind = (e) => e.classList.contains("note") ? "note" : "";
  function foldNotes() {
    let run = [], kind = "";
    const flush = () => {
      const fold = run.find((e) => e.classList.contains("fold"));
      // A lone job event is a fold of one too (Leto n1): its head opens it, so a phone can read the whole.
      if (fold ? run.length > 1 : run.length >= 2 || (run.length === 1 && run[0].classList.contains("room"))) {
        const host = fold || makeFold(kind);
        if (host !== run[0]) run[0].before(host);
        const notes = run.flatMap((e) => e.classList.contains("fold") ? [...e.querySelector(".fold-body").children] : [e]);
        host.querySelector(".fold-body").replaceChildren(...notes);
        for (const e of run) if (e !== host && e.classList.contains("fold")) e.remove();
        labelFold(host);
      }
      run = [];
    };
    for (const e of [...logEl.children]) {
      const k = foldKind(e);
      if (k !== kind) { flush(); kind = k; }
      if (k) run.push(e);
    }
    flush();
  }
  function makeFold(kind) {
    const f = make("div", "note fold fold-" + kind);
    f.tabIndex = -1;
    const head = make("button", "note-head");
    head.type = "button";
    head.setAttribute("aria-expanded", "false");
    const body = make("div", "note-body fold-body");
    body.hidden = true;
    head.onclick = () => setOpen(f, body.hidden);
    f.onclick = (e) => { if (e.target === f) head.click(); };
    f.append(head, body);
    return f;
  }
  // "7 job events · 3 TODO changes · Hermes heavy #51 started · #1002 added · …": how many of each, then
  // the newest few in a word or two each (the mock's quiet row, TODO #1203).
  function labelFold(f) {
    const notes = [...f.querySelector(".fold-body").children];
    const rooms = notes.filter((n) => n.classList.contains("room")).length, todos = notes.length - rooms;
    const counts = [rooms ? rooms + (rooms === 1 ? " job event" : " job events") : "", todos ? todos + (todos === 1 ? " TODO change" : " TODO changes") : ""].filter(Boolean).join(" · ");
    const shorts = notes.map((n) => n.classList.contains("room") ? n.dataset.short : (n.dataset.ref ? "#" + n.dataset.ref + " " : "") + (n.dataset.verb || "changed"));
    f.querySelector(".note-head").replaceChildren(make("b", "note-who", counts),
      make("span", "note-what", " · "), make("span", "note-title", shorts.slice(-4).reverse().join(" · ") + (shorts.length > 4 ? " · …" : "")));
    if (notes.some((n) => state.open.has("f" + n.dataset.id))) setOpen(f, true);
  }
  function renderMsg(m, prev) {
    if (m.kind) return renderNote(m);
    const mine = m.from === "user";
    const box = make("div", "msg " + (mine ? "user" : "agent"));
    box.dataset.id = m.id;
    box.tabIndex = -1;
    if (!mine && m.agent && m.via === "mcp") tint(box, m.agent).classList.add("named");
    // An agent's message to another agent: the user overhears it.
    if (!mine && m.to) box.classList.add("aside");
    // The user's own message is a bubble with its time and ticks inside (TODO #1203, d2): no name line.
    if (!sameGroup(prev, m) && !mine) {
      box.classList.add("first");
      // An agent's message: its letter in its colour, then name, to whom, time (d3).
      const av = make("div", "av", (agentLabel(m) || "?").slice(0, 1).toUpperCase());
      av.setAttribute("aria-hidden", "true");
      box.append(av);
      const meta = make("div", "meta");
      const via = m.via && !["web", "mcp", "todo"].includes(m.via) ? " · " + m.via : "";
      meta.append(make("span", "who", agentLabel(m) + via));
      if (m.to) { meta.append(tint(make("span", "to", "→ " + toLabel(m.to)), m.to === "all" ? "" : m.to)); meta.lastChild.setAttribute("aria-label", "to " + toLabel(m.to)); }
      // To the user: the lead's word with no addressee (the server names one for the others' defaults, Leto n3).
      else if (m.from === "agent" && (!rooms() || m.agent === leadName())) { meta.append(make("span", "to", "→ you")); meta.lastChild.setAttribute("aria-label", "to you"); }
      const at = make("span", null, clock(m.at));
      at.title = new Date(m.at).toLocaleString();
      meta.append(at);
      box.append(meta);
    } else if (!sameGroup(prev, m)) box.classList.add("first");
    const bubble = make("div", "bubble");
    // A message the renderer cannot take is shown as plain text, not allowed
    // to take the whole log down with it.
    try { bubble.innerHTML = md(m.text); } catch (e) { bubble.textContent = m.text; }
    // A long message from an agent shows its first lines and a button for
    // the rest (TODO #1002): one report took the whole screen.
    const lines = m.text.split("\n").length;
    if (!mine && (lines > longLines || m.text.length > longChars)) {
      const text = make("div", "long-text");
      text.append(...bubble.childNodes);
      bubble.append(text);
      const more = make("button", "more", "Show all " + lines + (lines === 1 ? " line" : " lines"));
      more.type = "button";
      more.setAttribute("aria-expanded", "false");
      more.onclick = () => {
        const whole = bubble.classList.toggle("whole");
        more.setAttribute("aria-expanded", String(whole));
        more.textContent = whole ? "Show less" : "Show all " + lines + (lines === 1 ? " line" : " lines");
        if (whole) state.open.add("m" + m.id); else state.open.delete("m" + m.id);
      };
      bubble.append(more);
      if (state.open.has("m" + m.id)) more.click();
    }
    if (m.images && m.images.length) {
      // The pictures the user showed; a click opens one whole.
      const pics = make("div", "pics");
      for (const img of m.images) {
        const link = make("a");
        link.href = "/chat/api/image/" + encodeURIComponent(img.name);
        link.target = "_blank";
        link.rel = "noopener";
        const pic = make("img");
        pic.src = link.href;
        pic.loading = "lazy";
        pic.alt = "image " + img.width + "×" + img.height;
        if (img.width && img.height) { pic.width = img.width; pic.height = img.height; }
        link.append(pic);
        pics.append(link);
      }
      bubble.append(pics);
    }
    for (const pre of bubble.querySelectorAll("pre")) {
      const b = make("button", "copy-code", "Copy");
      b.type = "button";
      b.onclick = () => copy(pre.textContent.replace(/Copy$/, ""));
      pre.append(b);
    }
    const actions = make("div", "actions");
    const act = (label, title, fn) => { const b = make("button", null, label); b.type = "button"; b.title = title; b.onclick = fn; actions.append(b); };
    act("Copy", "Copy the text", () => copy(m.text));
    act("Quote", "Quote it in your reply", () => setQuote(m.text));
    act("→ TODO", "Put it on the TODO list", () => confirmTodo(m.text, () => addTodoFromText(m.text, m.id)));
    if (mine && !wasDelivered(m)) {
      act("Unsend", "Take it back: the agent has not received it yet", () => unsend(m.id));
    }
    bubble.append(actions);
    box.append(bubble);
    if (mine) {
      const t = make("span", "t");
      const at = make("span", null, clock(m.at));
      at.title = new Date(m.at).toLocaleString();
      t.append(at, " · ", ticks(m));
      bubble.append(t);
    } else {
      if (m.id > readUpTo(m)) box.classList.add("unread");
      const foot = make("div", "foot");
      if (ackedBy(m).length) foot.append(ackedLine(m));
      box.append(foot);
    }
    return box;
  }
  function dayFor(m, prev) {
    if (prev && new Date(prev.at).toDateString() === new Date(m.at).toDateString()) return null;
    return make("div", "day", dayLabel(m.at));
  }
  const sorted = () => [...state.msgs.values()].sort((a, b) => a.id - b.id);
  function rerenderLog() {
    if (state.searching) return;
    quietly(() => layOut());
  }
  function layOut() {
    const stick = nearBottom();
    logEl.replaceChildren();
    let prev = null;
    const frag = document.createDocumentFragment();
    const shown = sorted().filter(visible);
    const firstUnread = shown.find((m) => m.from === "agent" && !m.kind && m.id > readUpTo(m));
    for (const m of shown) {
      const day = dayFor(m, prev);
      if (day) frag.append(day);
      if (firstUnread && m.id === firstUnread.id && state.ready) {
        const n = shown.filter((x) => x.from === "agent" && !x.kind && x.id >= firstUnread.id).length;
        frag.append(make("div", "unread-line", n + " new"));
      }
      frag.append(renderMsg(m, prev));
      prev = m;
    }
    logEl.append(frag);
    foldNotes();
    rove();
    logEl.classList.toggle("team", rooms() && state.tab === "team");
    $("empty").hidden = state.msgs.size > 0;
    $("emptyTab").hidden = !(rooms() && state.tab === "team" && !shown.length);
    if (stick) toBottom();
  }
  const nearBottom = () => scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight < 80;
  function toBottom() { scrollEl.scrollTop = scrollEl.scrollHeight; state.unseenBelow = 0; $("jump").hidden = true; }
  function addMessages(msgs, notify) {
    const fresh = msgs.filter((m) => !state.msgs.has(m.id)).sort((a, b) => a.id - b.id);
    if (!fresh.length) return;
    const stick = nearBottom();
    if (fresh[0].id < state.lastId) {
      // Something older than what is shown: lay the whole log out again.
      for (const m of fresh) state.msgs.set(m.id, m);
      state.lastId = Math.max(state.lastId, fresh[fresh.length - 1].id);
      rerenderLog();
      return;
    }
    if (state.searching) {
      // The search results stay on screen; the log is laid out again after.
      for (const m of fresh) { state.msgs.set(m.id, m); state.lastId = Math.max(state.lastId, m.id); }
      return;
    }
    // The newest message this tab shows is where the new ones join on.
    let prev = null;
    for (const m of state.msgs.values()) if (visible(m) && (!prev || m.id > prev.id)) prev = m;
    const frag = document.createDocumentFragment();
    let shownFresh = 0;
    for (const m of fresh) {
      state.msgs.set(m.id, m);
      state.lastId = Math.max(state.lastId, m.id);
      state.oldestId = state.oldestId ? Math.min(state.oldestId, m.id) : m.id;
      if (notify && m.from === "agent" && tabOf(m) === "main") alertAgent(m);
      if (m.kind === "todo" && m.ref) state.flash.add(m.ref);
      if (!visible(m)) continue;
      const day = dayFor(m, prev);
      if (day) frag.append(day);
      frag.append(renderMsg(m, prev));
      prev = m;
      shownFresh++;
    }
    logEl.append(frag);
    foldNotes();
    rove();
    $("empty").hidden = state.msgs.size > 0;
    if (shownFresh) $("emptyTab").hidden = true;
    if (stick || fresh.some((m) => m.from === "user" && !m.kind && visible(m))) toBottom();
    else if (state.ready && shownFresh) {
      state.unseenBelow += shownFresh;
      $("jumpCount").textContent = state.unseenBelow + " new";
      $("jump").hidden = false;
    }
  }
  async function unsend(id) {
    try {
      await api("/chat/api/unsend", { id });
      dropMessages([id]);
    } catch (e) { toast("Not taken back: " + e.message); }
  }
  function dropMessages(ids) {
    let gone = false;
    for (const id of ids) {
      if (!state.msgs.has(id)) continue;
      state.msgs.delete(id);
      gone = true;
    }
    if (gone) rerenderLog();
  }
  // ---- The keyboard in the log: one tab stop, the newest message, or the
  // one the keys are on while they are in the log; the arrows, Home and End
  // go from message to message, and a message's actions show while it has
  // focus.
  const logItems = () => [...logEl.querySelectorAll(":scope > .msg, :scope > .note")];
  function rove(to) {
    const items = logItems();
    const here = logEl.contains(document.activeElement) && items.find((e) => e.tabIndex === 0);
    const keep = to || here || items[items.length - 1];
    for (const e of items) {
      e.tabIndex = e === keep ? 0 : -1;
      // Its links and buttons are on the way only from the message itself.
      for (const inner of e.querySelectorAll("a, button")) inner.tabIndex = e.tabIndex;
    }
  }
  logEl.addEventListener("focusin", (e) => {
    const item = e.target.closest(".msg, .note");
    if (item && item.parentElement === logEl) rove(item);
  });
  logEl.addEventListener("keydown", (e) => {
    const items = logItems(), at = items.indexOf(e.target);
    if (at < 0) return;
    if ((e.key === "Enter" || e.key === " ") && e.target.classList.contains("note") && e.target.onclick) {
      e.preventDefault();
      e.target.click();
      return;
    }
    const next = { ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: items.length - 1 }[e.key];
    if (next === undefined) return;
    e.preventDefault();
    const to = items[Math.min(Math.max(next, 0), items.length - 1)];
    rove(to);
    to.focus();
  });

  // ---- Search: the whole history on the server, messages holding every word.
  let searchTimer = 0, searchSeq = 0;
  async function runSearch() {
    const q = $("search").value.trim();
    const seq = ++searchSeq;
    const count = $("searchCount");
    if (!q) {
      state.searching = false;
      count.hidden = true;
      logEl.classList.remove("searching");
      $("older").hidden = !state.more;
      rerenderLog();
      toBottom();
      return;
    }
    try {
      const r = await fetch("/chat/api/search?limit=200&q=" + encodeURIComponent(q), { cache: "no-store" });
      if (!r.ok) throw new Error(await r.text());
      const data = await r.json();
      if (seq !== searchSeq) return;
      state.searching = true;
      logEl.classList.add("searching");
      $("older").hidden = true;
      quietly(() => {
        logEl.replaceChildren();
        let prev = null;
        for (const m of data.messages.slice().reverse()) {
          const day = dayFor(m, prev);
          if (day) logEl.append(day);
          logEl.append(renderMsg(m, null));
          prev = m;
        }
        rove();
      });
      count.textContent = data.total + (data.total === 1 ? " match" : " matches") +
        (data.total > data.messages.length ? " · newest " + data.messages.length : "");
      count.hidden = false;
      toBottom();
    } catch (e) { toast("Search failed: " + e.message); }
  }
  $("search").addEventListener("input", () => { clearTimeout(searchTimer); searchTimer = setTimeout(runSearch, 250); });
  $("search").addEventListener("keydown", (e) => {
    if (e.key === "Escape") { $("search").value = ""; runSearch(); input.focus(); }
    if (e.key === "Enter") { clearTimeout(searchTimer); runSearch(); }
  });
  function refreshTicks() {
    for (const box of logEl.querySelectorAll(".msg.user")) {
      const m = state.msgs.get(+box.dataset.id), old = box.querySelector(".ticks");
      if (!m || !old) continue;
      const t = ticks(m);
      if (old.textContent !== t.textContent) old.replaceWith(t);
      // Once delivered, a message can no longer be taken back.
      if (wasDelivered(m)) {
        for (const b of box.querySelectorAll(".actions button")) if (b.textContent === "Unsend") b.remove();
      }
    }
    for (const box of logEl.querySelectorAll(".msg.agent")) {
      const m = state.msgs.get(+box.dataset.id);
      if (!m) continue;
      box.classList.toggle("unread", m.id > readUpTo(m));
      const foot = box.querySelector(".foot"), old = foot && foot.querySelector(".acked");
      const want = ackedBy(m).join(", ");
      if (foot && (old ? old.dataset.by : "") !== want) {
        if (old) old.remove();
        if (want) foot.append(ackedLine(m));
      }
    }
  }
  // An agent's message to another: who acknowledged it, under it.
  function ackedLine(m) {
    const span = make("span", "ticks seen acked", "✓✓ " + ackedBy(m).join(", "));
    span.dataset.by = ackedBy(m).join(", ");
    span.title = "Acknowledged by " + span.dataset.by;
    return span;
  }

  // ---- Unread, notifications, read marks
  const attentive = () => document.visibilityState === "visible" && document.hasFocus();
  function updateTitle() {
    let n = 0, team = 0;
    for (const m of state.msgs.values()) {
      if (m.from !== "agent" || m.kind) continue;
      if (tabOf(m) === "team") { if (m.id > state.teamSeen) team++; } else if (m.id > state.marks.read) n++;
    }
    document.title = (n ? "(" + n + ") " : "") + baseTitle;
    const badge = (id, count, here) => { $(id).textContent = count; $(id).hidden = !count || here; };
    badge("mainBadge", n, state.tab === "main");
    badge("teamBadge", team, state.tab === "team");
  }
  function alertAgent(m) {
    if (m.kind || attentive() || !("Notification" in window) || Notification.permission !== "granted") return;
    const n = new Notification(agentLabel(m) + (m.to ? " → " + toLabel(m.to) : ""), { body: m.text.slice(0, 240), tag: "mcp-coder-chat" });
    n.onclick = () => { window.focus(); n.close(); };
  }
  async function markRead() {
    if (attentive() && rooms() && state.tab === "team") {
      // What the agents say to each other is read on this page alone.
      let top = state.teamSeen;
      for (const m of state.msgs.values()) if (tabOf(m) === "team") top = Math.max(top, m.id);
      if (top > state.teamSeen) { state.teamSeen = top; store.set("teamSeen", top); refreshTicks(); updateTitle(); }
    }
    let upTo = 0;
    for (const m of state.msgs.values()) if (m.from === "agent" && tabOf(m) === "main") upTo = Math.max(upTo, m.id);
    if (rooms() && state.tab !== "main") return;
    if (!attentive() || upTo <= state.marks.read || state.reading) return;
    state.reading = true;
    try {
      const r = await post("/chat/api/read", { upTo });
      if (r.ok) { state.marks = (await r.json()).marks; refreshTicks(); updateTitle(); }
    } catch (e) { /* the next poll retries */ }
    state.reading = false;
  }
  function setupNotify() {
    const btn = $("notify");
    if (!("Notification" in window) || Notification.permission !== "default") return;
    btn.hidden = false;
    btn.onclick = async () => { await Notification.requestPermission(); btn.hidden = Notification.permission === "default"; };
  }

  // ---- The Now column (TODO #1002): redrawn each second in place, so a row
  // with the focus or the pointer keeps it.
  // A row of the Now column: its parts, each a span (or the tag given) of a
  // class and words, made again only when its shape changes; a pointed-at
  // row keeps its title (TODO #867), so a tooltip can be read.
  function syncRows(box, rows) {
    const old = new Map([...box.children].map((c) => [c.dataset.key, c]));
    rows.forEach((r, i) => {
      let e = old.get(r.key);
      if (e && e.tagName !== (r.tag || "div").toUpperCase()) e = null;
      if (e) old.delete(r.key);
      else {
        e = make(r.tag || "div");
        e.dataset.key = r.key;
        if (r.tag === "button") e.type = "button";
      }
      if (r.onclick) e.onclick = r.onclick;
      if (e.className !== r.cls) e.className = r.cls;
      const shape = r.parts.map((p) => p.cls).join("|");
      if (e.dataset.shape !== shape) {
        e.replaceChildren(...r.parts.map((p) => make(p.tag || "span", p.cls)));
        e.dataset.shape = shape;
      }
      r.parts.forEach((p, j) => { if (e.children[j].textContent !== (p.text || "")) e.children[j].textContent = p.text || ""; });
      if (!e.matches(":hover") && e.title !== (r.title || "")) e.title = r.title || "";
      // The whole row in its accessible name where its words are cut (Leto a4): not only a tooltip.
      if (r.label && e.getAttribute("aria-label") !== r.label) e.setAttribute("aria-label", r.label);
      if (box.children[i] !== e) box.insertBefore(e, box.children[i] || null);
    });
    for (const e of old.values()) e.remove();
  }
  // A section of the Now column, made once: its heading, its count, its body.
  function nowSection(key, title) {
    const now = $("now");
    let sec = now.querySelector('[data-sec="' + key + '"]');
    if (!sec) {
      sec = now.appendChild(make("section", "sec"));
      sec.dataset.sec = key;
      const h = sec.appendChild(make("h2", null));
      h.append(make("span", "sec-title", title), make("span", "sec-count"));
      sec.appendChild(make("div", "sec-body"));
    }
    return sec;
  }
  function setText(el, text) { if (el.textContent !== text) el.textContent = text; }
  function drawNow(n) {
    const mach = nowSection("machine", "Machine");
    setText(mach.querySelector(".sec-count"), n.agents.length ? n.agents.length + (n.agents.length === 1 ? " agent" : " agents") : "");
    mach.hidden = !n.machine && !n.warn.length && !n.jobs.length;
    const meters = [];
    if (n.machine) {
      if (n.machine.cpu != null) meters.push({ key: "cpu", label: "CPU", pct: n.machine.cpu, text: n.machine.cpu + "%" });
      meters.push({ key: "ram", label: "RAM", pct: n.machine.ram, text: n.machine.ramText });
    }
    const body = mach.querySelector(".sec-body");
    syncRows(body, [
      ...meters.map((x) => ({ key: x.key, cls: "meter", title: x.key === "ram" ? machineTitle(state.activity.machine) : "",
        parts: [{ cls: "meter-label", text: x.label }, { cls: "bar" }, { cls: "meter-text", text: x.text }] })),
      ...n.warn.map((w) => ({ key: w.key, cls: "now-warn", title: w.title, parts: [{ cls: "warn-text", text: w.text }] })),
      ...n.jobs.map((j) => ({ key: j.key, cls: "now-job", title: j.title, parts: [{ cls: "job-text", text: j.text }] })),
    ]);
    for (const x of meters) {
      const bar = body.querySelector('[data-key="' + x.key + '"] .bar');
      const w = Math.max(0, Math.min(100, x.pct)) + "%";
      if (bar && bar.style.getPropertyValue("--fill") !== w) bar.style.setProperty("--fill", w);
    }
    const lanes = nowSection("lanes", "Lanes");
    setText(lanes.querySelector(".sec-count"), n.busy + " of " + lanesShown.length + " busy");
    const lb = lanes.querySelector(".sec-body");
    syncRows(lb, [
      ...n.lanes.map((r) => ({ key: r.key, cls: "lane" + (r.busy ? "" : " free"), title: r.title,
        parts: [{ cls: "lane-name", text: r.lane }, { tag: "b", cls: "lane-who", text: r.who }, { cls: "tag run", text: r.tag }, { cls: "lane-sub", text: r.sub }] })),
      ...(n.queue.length ? [{ key: "waiting", cls: "queue", title: n.waitingTitle, parts: [{ cls: "queue-text", text: "Waiting: " + n.queue.length }] }] : []),
      ...n.queue.map((q) => ({ key: q.key, cls: "lane queued", title: q.title, label: q.who + ", waiting " + q.tag + ", " + q.sub + (q.title ? ", " + q.title : ""),
        parts: [{ cls: "lane-name", text: "" }, { tag: "b", cls: "lane-who", text: q.who }, { cls: "tag wait", text: q.tag }, { cls: "lane-sub", text: q.sub }] })),
    ]);
    const tr = nowSection("trains", "Trains");
    tr.hidden = !n.trains.length;
    syncRows(tr.querySelector(".sec-body"), n.trains.map((t) => ({ key: t.key, cls: "lane", title: t.title,
      parts: [{ cls: "lane-name", text: t.name }, { tag: "b", cls: "lane-who", text: t.text }, { cls: "tag " + (t.bad ? "bad" : "run"), text: t.tag }, { cls: "lane-sub", text: t.sub }] })));
    const ag = nowSection("agents", "Agents");
    const counts = {};
    for (const x of n.agents) counts[x.state] = (counts[x.state] || 0) + 1;
    setText(ag.querySelector(".sec-count"), [counts.running ? counts.running + " working" : "", counts.waiting ? counts.waiting + " waiting" : "", counts.free ? counts.free + " free" : ""].filter(Boolean).join(" · "));
    ag.hidden = !n.agents.length;
    const agBody = ag.querySelector(".sec-body");
    agBody.classList.add("agents");
    // Pointed at or holding the focus, the agents keep the order shown, so
    // nothing moves under the mouse (TODO #867).
    const shown = [...agBody.children].map((b) => b.dataset.key.slice(6));
    const order = chipOrder(n.agents.map((x) => x.name), shown, agBody.matches(":hover") || agBody.contains(document.activeElement));
    const byName = new Map(n.agents.map((x) => [x.name, x]));
    syncRows(agBody, order.map((name) => byName.get(name)).map((x) => ({ key: "agent:" + x.name, tag: "button", cls: "ag" + (x.state === "off" ? " off" : ""), title: x.title,
      onclick: () => showAgent(x.name), parts: [{ cls: "dot " + x.state }, { tag: "b", cls: "ag-name", text: x.name }, { cls: "ag-what", text: x.what }] })));
    for (const b of agBody.children) {
      const x = n.agents.find((y) => "agent:" + y.name === b.dataset.key);
      // Names in the text colour, the state in the dot (Leto v2): no hue here.
      if (x && !b.matches(":hover") && b.getAttribute("aria-label") !== x.title) b.setAttribute("aria-label", x.title);
    }
  }
  function drawActivity() {
    const a = state.activity;
    if (!a) return;
    const working = a.working || [], at = shownAt();
    // The Now column (TODO #1002) and, on a narrow window, the one line that
    // opens it. Nothing is laid out again under the mouse: each row keeps
    // its element and only its words change in place (TODO #867).
    const chips = chipsOf(state.agents, working, at, a.waiting, a.free, (state.day && state.day.signedOff) || []);
    const n = nowOf(a, chips, at);
    // With no agent in the room, the last call says what was done.
    if (!chips.length) {
      const note = a.last ? "Agent idle " + ago(at - Date.parse(a.last.ended)) + " · last: " + a.last.tool + (a.last.summary ? " " + a.last.summary : "") + (a.last.failed ? " (failed)" : "")
        : "No agent calls since the server started";
      n.jobs.unshift({ key: "note", text: note + (a.notifier ? " · notifier on" : ""), title: "" });
      n.line = n.line || note;
    }
    drawNow(n);
    const strip = $("activity");
    setText(strip.querySelector(".strip-text"), n.line || "Nothing running");
    strip.querySelector(".dot").className = "dot " + (n.trains.some((t) => t.bad) ? "bad" : n.busy ? "running" : "idle");
    if (strip.getAttribute("aria-label") !== n.lineTitle) strip.setAttribute("aria-label", n.lineTitle);
    // The rows tick every second, so they are not read out; who is
    // working, waiting or idle is, when it changes.
    const spoken = working.length
      ? [...new Map(working.map((w) => [w.agent || "Agent", w])).entries()].map(([who, w]) =>
        who + (w.tool === "chat" && /waiting/.test(w.summary || "") ? " is waiting for you" : " is working")).join(", ")
      : a.last ? (a.last.agent || "Agent") + " is idle" : "";
    if (spoken !== state.spoken) {
      if (state.spoken !== undefined && spoken) say(spoken);
      state.spoken = spoken;
    }
    tickAgents();
  }
  // The Now column on a narrow window: the line opens it over the chat (a
  // sheet from the foot on a phone); Esc, the line again or a tap beside it
  // closes it, and the focus goes back to the line.
  function setNow(open) {
    $("app").classList.toggle("now-open", open);
    $("activity").setAttribute("aria-expanded", String(open));
    $("nowScrim").hidden = !open;
    if (open) $("now").focus();
    else if ($("now").contains(document.activeElement)) $("activity").focus();
  }
  $("activity").onclick = () => setNow(!$("app").classList.contains("now-open"));
  // Wide again, the column is in the page: no drawer stays open over it.
  window.matchMedia("(min-width: 1280px)").addEventListener("change", (e) => { if (e.matches) setNow(false); });
  $("nowScrim").onclick = () => setNow(false);
  $("now").addEventListener("keydown", (e) => { if (e.key === "Escape" && $("app").classList.contains("now-open")) { e.stopPropagation(); setNow(false); } });
  // A chip opens the Agents tab at its agent.
  function showAgent(name) {
    if ($("tabAgents").hidden) return;
    showPanel("agents");
    const row = [...$("agentList").querySelectorAll(".agent-row")].find((r) => r.dataset.agent === name);
    if (!row) return;
    reveal(row, $("agentsPane"));
    row.classList.remove("flash");
    void row.offsetWidth;
    row.classList.add("flash");
  }
  setInterval(drawActivity, 1000);

  // ---- TODO list
  const statusOrder = ["pending", "working", "done"];
  const statusLabel = { pending: "pending", working: "in work", done: "finished" };
  const nextStatus = (s) => statusOrder[(statusOrder.indexOf(s) + 1) % statusOrder.length];
  async function todoOp(body) {
    try {
      const data = await api("/chat/api/todo", body);
      applyTodos(data.todos || state.todos, true);
      return data.todo;
    } catch (e) { toast("TODO not changed: " + e.message); return null; }
  }
  // Text becomes an item only once confirmed: a message's → TODO, the TODO
  // tab's Add and the composer's pin button are easy to press by mistake
  // (Mike #9130, TODO #462). Enter adds, Esc cancels.
  function confirmTodo(text, add) {
    const d = $("todoConfirm");
    $("todoConfirmText").textContent = text.trim().split("\n")[0].slice(0, 200);
    d.returnValue = "";
    d.onclose = () => { if (d.returnValue === "add") add(); };
    d.onkeydown = (e) => { if (e.repeat) e.preventDefault(); }; // a held Enter does not add at once
    d.showModal();
    d.querySelector('button[value="add"]').focus();
  }
  // An item filed from a message names it, so the finding can be read again
  // however far back the chat it is.
  function addTodoFromText(text, from) {
    const lines = text.trim().split("\n");
    todoOp({ op: "add", text: lines[0].replace(/^[#>*\-\s]+/, "").slice(0, 2000), note: lines.slice(1).join("\n").trim(), from: from || undefined });
    showPanel("todo");
  }
  // A message by its id, however old: read from the server and shown in a
  // dialog, which works the same with the side panel open on a phone.
  async function showMessage(id) {
    let m = state.msgs.get(id);
    if (!m) {
      try {
        const r = await fetch("/chat/api/history?limit=1&before=" + (id + 1), { cache: "no-store" });
        const data = r.ok ? await r.json() : null;
        m = data && (data.messages || []).find((x) => x.id === id);
      } catch (e) { /* said below */ }
    }
    if (!m) { toast("Message #" + id + " is no longer in the chat"); return; }
    $("msgDialogTitle").textContent = "#" + m.id + " · " + agentLabel(m) + " · " + new Date(m.at).toLocaleString();
    const body = $("msgDialogBody");
    try { body.innerHTML = md(m.text); } catch (e) { body.textContent = m.text; }
    $("msgDialog").showModal();
  }
  $("msgDialogClose").onclick = () => $("msgDialog").close();
  function inlineEdit(host, value, multiline, save, back) {
    state.editing = true;
    const field = make(multiline ? "textarea" : "input", "edit");
    field.value = value;
    if (multiline) field.rows = 3;
    host.replaceChildren(field);
    field.focus();
    field.select();
    let done = false;
    const finish = (keep) => {
      if (done) return;
      done = true;
      state.editing = false;
      if (keep && field.value.trim() !== value.trim()) save(field.value);
      else renderTodos(true);
    };
    field.addEventListener("keydown", (e) => {
      // Ended from the keys, the keys go back where the edit began.
      if (e.key === "Escape") { e.preventDefault(); state.refocus = back; finish(false); }
      else if (e.key === "Enter" && (!multiline || e.ctrlKey || e.metaKey)) { e.preventDefault(); state.refocus = back; finish(true); }
    });
    field.addEventListener("blur", () => finish(true));
  }
  function renderItem(item) {
    const row = make("div", "item " + item.status + (item.side ? " side" : ""));
    row.dataset.id = item.id;
    // The mock's row (TODO #1203, Leto v1): its number in a column, the text, one muted line under it
    // (owner · state · when); the pills, links and buttons only once it is opened.
    const num = make("span", "item-num", "#" + item.id);
    if (state.flash.has(item.id)) { row.classList.add("flash"); state.flash.delete(item.id); }
    const st = make("button", "state " + item.status, statusLabel[nextStatus(item.status)] === "in work" ? "Start" : statusLabel[nextStatus(item.status)] === "finished" ? "Finish" : "Reopen");
    st.type = "button";
    st.title = statusLabel[item.status] + " — click for " + statusLabel[nextStatus(item.status)];
    // Its mark is drawn by the stylesheet, which a screen reader would read.
    st.setAttribute("aria-label", st.title);
    st.onclick = () => todoOp({ op: "set", id: item.id, status: nextStatus(item.status) });
    // Its title, two lines at most, and who has it and since when; the item
    // opens to the whole title and its note, from the title or its Note
    // button. A double click edits, as the Edit button does.
    const body = make("div", "item-body");
    const text = make("div", "item-text", item.text);
    // The title's own clicks and keys only: while it is edited, the field
    // inside it takes its clicks, double clicks, spaces and Enter.
    text.ondblclick = (e) => { if (e.target === text) inlineEdit(text, item.text, false, (v) => todoOp({ op: "set", id: item.id, text: v })); };
    // The title is a button for the keys too: one with no note has nothing
    // else that unfolds it.
    text.tabIndex = 0;
    text.setAttribute("role", "button");
    text.onkeydown = (e) => {
      if (e.target === text && (e.key === "Enter" || e.key === " ")) { e.preventDefault(); flip(); }
    };
    body.append(text);
    const note = make("div", "item-note", item.note || "");
    note.title = "Double-click to edit";
    note.ondblclick = (e) => { if (e.target === note) inlineEdit(note, item.note || "", true, (v) => todoOp({ op: "set", id: item.id, note: v })); };
    const meta = make("div", "item-meta");
    // Who added it shows once the item is open.
    const by = item.agent ? tint(make("span", "tag named", item.agent), item.agent) : make("span", "tag " + item.by, item.by === "user" ? "you" : "agent");
    meta.append(make("span", "item-id", "#" + item.id), by);
    if (item.owner) {
      const owner = tint(make("span", "tag named owner", "→ " + item.owner), item.owner);
      owner.title = "Given to " + item.owner;
      meta.append(owner);
    }

    if (item.from) {
      const from = make("button", "from-link", "from #" + item.from);
      from.type = "button";
      from.title = "Show the message this item came from";
      from.onclick = () => showMessage(item.from);
      meta.append(from);
    }
    const when = make("span", null, ago(now() - Date.parse(item.updated)) + " ago");
    when.title = "Updated " + new Date(item.updated).toLocaleString();
    meta.append(when);
    const toggle = item.note ? make("button", "note-toggle") : null;
    // Open or folded in place, so a double click on the title still edits
    // it, and kept so through the panel's next render.
    const show = (on) => {
      if (on) state.openItems.add(item.id);
      else state.openItems.delete(item.id);
      row.classList.toggle("open", on);
      note.hidden = !item.note || !on;
      by.hidden = !on;
      text.title = (on ? "Click to fold it" : "Click to read it whole") + "; double-click to edit";
      text.setAttribute("aria-expanded", String(on));
      if (toggle) {
        toggle.textContent = on ? "Hide note" : "Note";
        toggle.setAttribute("aria-expanded", String(on));
      }
    };
    const flip = () => { show(!row.classList.contains("open")); reveal(row, $("todoPane")); };
    text.onclick = (e) => { if (e.target === text) flip(); };
    if (toggle) {
      toggle.type = "button";
      toggle.onclick = flip;
      meta.append(toggle);
    }
    show(state.openItems.has(item.id));
    // Who has it: its owner, else who filed it (an agent files its own work without giving it: Leto n5).
    const holder = item.owner || item.agent || (item.by === "user" ? "you" : "nobody");
    const sub = make("div", "item-sub", [holder, statusLabel[item.status], ago(now() - Date.parse(item.updated)) + " ago"].join(" · "));
    const showMeta = () => { const on = row.classList.contains("open"); meta.hidden = !on; sub.hidden = on; };
    body.append(sub, meta, note);
    const tools = make("div", "item-tools");
    // The text and the note are edited from these too, for the keyboard.
    const editBtn = make("button", null, "Edit");
    editBtn.type = "button";
    editBtn.title = "Edit the text (Enter saves, Esc leaves it)";
    editBtn.dataset.act = "edit";
    editBtn.onclick = () => inlineEdit(text, item.text, false, (v) => todoOp({ op: "set", id: item.id, text: v }), { id: item.id, act: "edit" });
    const noteBtn = make("button", null, item.note ? "Note" : "+ Note");
    noteBtn.type = "button";
    noteBtn.title = "Edit the note (Ctrl+Enter saves, Esc leaves it)";
    noteBtn.dataset.act = "note";
    noteBtn.onclick = () => { note.hidden = false; inlineEdit(note, item.note || "", true, (v) => todoOp({ op: "set", id: item.id, note: v }), { id: item.id, act: "note" }); };
    const del = make("button", "danger", "Delete");
    del.type = "button";
    let armed = 0;
    del.onclick = () => {
      if (Date.now() - armed < 3000) { todoOp({ op: "del", id: item.id }); return; }
      armed = Date.now();
      del.textContent = "Sure?";
      setTimeout(() => { del.textContent = "Delete"; }, 3000);
    };
    tools.append(st, editBtn, noteBtn);
    if (state.agents.length || item.owner) {
      // Give the item to an agent, or take it back.
      const give = make("select", "give");
      give.title = "Give it to an agent";
      give.append(new Option("nobody", ""));
      for (const a of state.agents) give.append(new Option(a.name, a.name));
      if (item.owner && !state.agents.some((a) => a.name === item.owner)) give.append(new Option(item.owner + " (gone)", item.owner));
      give.value = item.owner || "";
      give.onfocus = () => { state.editing = true; };
      give.onblur = () => { state.editing = false; };
      give.onchange = () => { state.editing = false; todoOp({ op: "set", id: item.id, owner: give.value }); };
      tools.append(give);
    }
    // A side item is read-only work an agent takes while its build runs;
    // the row is marked by the stylesheet (TODO #153).
    const sideBtn = make("button", null, item.side ? "Not side" : "Side");
    sideBtn.type = "button";
    sideBtn.title = item.side ? "No longer a side item" : "Make it a side item: read-only work for while a build runs";
    sideBtn.onclick = () => todoOp({ op: "set", id: item.id, side: !item.side });
    tools.append(sideBtn);
    tools.append(del);
    row.append(num, body, tools);
    showMeta();
    new MutationObserver(showMeta).observe(row, { attributes: true, attributeFilter: ["class"] });
    return row;
  }
  function renderTodos(force) {
    if (state.editing && !force) return;
    const list = $("todoList");
    const groups = [
      ["working", "In work", state.todos.filter((t) => t.status === "working")],
      ["pending", "Pending", state.todos.filter((t) => t.status === "pending")],
      ["done", "Finished", state.todos.filter((t) => t.status === "done").sort((a, b) => Date.parse(b.updated) - Date.parse(a.updated))],
    ];
    list.replaceChildren();
    for (const [key, title, items] of groups) {
      if (!items.length) continue;
      const g = make("section", "group" + (state.collapsed[key] ? " closed" : ""));
      const head = make("button", "group-head");
      head.type = "button";
      head.append(make("span", "chev", "▾"), make("span", null, title), make("span", "count", "· " + items.length));
      head.onclick = () => { state.collapsed[key] = !state.collapsed[key]; store.set("collapsed", state.collapsed); g.classList.toggle("closed"); };
      const box = make("div", "items");
      for (const item of items) box.append(renderItem(item));
      g.append(head, box);
      list.append(g);
    }
    if (state.refocus) {
      const { id, act } = state.refocus;
      state.refocus = null;
      const back = list.querySelector('[data-id="' + id + '"] [data-act="' + act + '"]');
      if (back) back.focus();
    }
    $("todoEmpty").hidden = state.todos.length > 0;
    const open = state.todos.filter((t) => t.status !== "done").length;
    $("todoBadge").textContent = open;
    $("todoBadge").hidden = !open;
    $("tabTodo").textContent = open ? "TODO · " + open : "TODO";
  }
  function applyTodos(todos, force) {
    const key = JSON.stringify(todos);
    if (key === state.todoKey && !force) return;
    state.todoKey = key;
    state.todos = todos;
    renderTodos(force);
    if (state.agents.length) renderAgents();
  }
  function showTodo(id) {
    showPanel("todo");
    const item = state.todos.find((t) => t.id === id);
    if (item && item.status === "done" && state.collapsed.done) { state.collapsed.done = false; store.set("collapsed", state.collapsed); }
    state.flash.add(id);
    renderTodos(true);
    const row = $("todoList").querySelector('[data-id="' + id + '"]');
    if (row) reveal(row, $("todoPane"));
  }
  // Scrolls box just enough to show el, and nothing else: scrollIntoView
  // scrolls every scroller above it too, the page among them.
  function reveal(el, box) {
    const a = el.getBoundingClientRect(), b = box.getBoundingClientRect();
    if (a.top < b.top) box.scrollTop -= b.top - a.top;
    else if (a.bottom > b.bottom) box.scrollTop += Math.min(a.bottom - b.bottom, a.top - b.top);
  }
  // Adding sits behind the panel's + (TODO #1203, Leto v1); Esc in the field folds it again.
  $("todoAddOpen").onclick = () => {
    const open = $("todoForm").hidden;
    $("todoForm").hidden = !open;
    $("todoAddOpen").setAttribute("aria-expanded", String(open));
    if (open) { showPanel("todo"); $("todoInput").focus(); }
  };
  $("todoInput").addEventListener("keydown", (e) => { if (e.key === "Escape" && !$("todoInput").value) { e.stopPropagation(); $("todoForm").hidden = true; $("todoAddOpen").setAttribute("aria-expanded", "false"); $("todoAddOpen").focus(); } });
  $("todoForm").onsubmit = async (e) => {
    e.preventDefault();
    const v = $("todoInput").value.trim();
    if (!v) return;
    confirmTodo(v, async () => { if (await todoOp({ op: "add", text: v })) $("todoInput").value = ""; });
  };

  // ---- Agents: who joined the room, who leads, who is around
  const activeFor = 2 * 60 * 1000;
  async function agentOp(body) {
    try {
      const data = await api("/chat/api/agents", body);
      applyAgents(data.agents || []);
    } catch (e) { toast("Not changed: " + e.message); }
  }
  function renderAgents() {
    const list = $("agentList");
    list.replaceChildren();
    for (const a of state.agents) {
      const row = tint(make("div", "agent-row" + (a.lead ? " lead" : "")), a.name);
      row.dataset.agent = a.name;
      const head = make("div", "agent-head");
      head.append(make("span", "who-dot"), make("b", null, a.name));
      if (a.lead) head.append(make("span", "tag lead", "lead"));
      if (a.helper) head.append(make("span", "tag helper", "helper"));
      const day = state.day || {}, off = (day.signedOff || []).includes(a.name);
      if (day.stopped || off) head.append(make("span", "tag " + (off ? "off" : "on"), off ? "signed off" : "on"));
      head.append(make("span", "spacer"));
      row.append(head);
      const meta = make("div", "agent-meta");
      const doing = make("span", "agent-state");
      doing.dataset.agent = a.name;
      meta.append(doing);
      const open = state.todos.filter((t) => t.owner === a.name && t.status !== "done").length;
      if (open) meta.append(make("span", null, open + " open TODO" + (open > 1 ? "s" : "")));
      const jobs = (day.jobs || {})[a.name] || 0;
      if (jobs) meta.append(make("span", null, jobs + " job" + (jobs > 1 ? "s" : "") + " running"));
      // The room always has a lead: you change it by making another one lead.
      // From outside the room is only shown: it is changed at the PC.
      if (!a.lead && !state.remote) {
        const lead = make("button", null, "Make lead");
        lead.type = "button";
        lead.title = "The lead talks with you and gives the others their work";
        lead.onclick = () => agentOp({ op: "lead", name: a.name });
        head.append(lead);
        const help = make("button", null, a.helper ? "Not helper" : "Make helper");
        help.type = "button";
        help.title = "The helper may stop any agent's background job, as the lead may";
        help.onclick = () => agentOp({ op: "helper", name: a.helper ? "" : a.name });
        head.append(help);
      }
      if (!state.remote) {
        const rm = make("button", "danger", "Remove");
        rm.type = "button";
        rm.title = "Take it out of the chat; its name becomes free";
        let armed = 0;
        rm.onclick = () => {
          if (Date.now() - armed > 3000) { armed = Date.now(); rm.textContent = "Sure?"; setTimeout(() => { rm.textContent = "Remove"; }, 3000); return; }
          agentOp({ op: "remove", name: a.name });
        };
        head.append(rm);
      }
      row.append(meta);
      list.append(row);
    }
    tickAgents();
  }
  // Each second, in place: rebuilding the rows would take the focus off a
  // button in them.
  function tickAgents() {
    const working = (state.activity && state.activity.working) || [], at = shownAt();
    for (const el of $("agentList").querySelectorAll(".agent-state")) {
      const a = state.agents.find((x) => x.name === el.dataset.agent);
      if (!a) continue;
      el.textContent = agentState(a, working, at);
      const busy = working.some((w) => w.agent === a.name);
      el.closest(".agent-row").querySelector(".who-dot").classList.toggle("on", busy || (!!a.seen && at - Date.parse(a.seen) < activeFor));
    }
  }
  // Who the composer writes to: the lead by default (every agent when there
  // is none), everyone, or one agent. On a phone the picker beside the field
  // names them: the field's own words would wrap, and be cut.
  const phone = window.matchMedia("(max-width: 640px)");
  // ---- The phone's header (TODO #1002): the theme, the notifications, sign
  // out, clear and stop go into a ⋯ menu, the same buttons moved, so each
  // keeps its handler and its state; on a wider window they are back in the
  // header, Stop for today apart after the divider.
  const menuButtons = ["theme", "notify", "signout", "clear", "dayStop"];
  function placeMenu() {
    const menu = $("moreMenu"), top = $("more").parentElement;
    if (phone.matches) for (const id of menuButtons) menu.append($(id));
    else {
      for (const id of menuButtons.slice(0, 4)) top.insertBefore($(id), top.querySelector(".divider"));
      top.insertBefore($("dayStop"), $("more"));
      setMenu(false);
    }
  }
  function setMenu(open) {
    $("moreMenu").hidden = !open;
    $("more").setAttribute("aria-expanded", String(open));
    if (open) { const first = [...$("moreMenu").children].find((b) => !b.hidden); if (first) first.focus(); }
  }
  $("more").onclick = () => setMenu($("moreMenu").hidden);
  // On a phone the search is an icon until asked for (TODO #1203, Leto v3); a wide window shows the field.
  $("searchOpen").onclick = () => {
    const top = $("searchOpen").parentElement, open = !top.classList.contains("search-open");
    top.classList.toggle("search-open", open);
    $("searchOpen").setAttribute("aria-expanded", String(open));
    if (open) $("search").focus();
  };
  $("agentsOpen").onclick = () => showPanel("agents");
  // A pick closes it, but for Clear: its first press only asks "Sure?".
  $("moreMenu").addEventListener("click", (e) => { const b = e.target.closest("button"); if (b && b.id !== "clear") setMenu(false); });
  $("moreMenu").addEventListener("keydown", (e) => { if (e.key === "Escape") { e.stopPropagation(); setMenu(false); $("more").focus(); } });
  document.addEventListener("pointerdown", (e) => { if (!$("moreMenu").hidden && !e.target.closest("#moreMenu, #more")) setMenu(false); });
  phone.addEventListener("change", placeMenu);
  placeMenu();
  function renderTo() {
    const pick = $("to");
    const names = state.agents.map((a) => a.name), lead = leadName();
    if (state.to === lead || (state.to && state.to !== "all" && !names.includes(state.to))) state.to = "";
    const options = lead ? [new Option(phone.matches ? lead : lead + " (lead)", ""), new Option("Everyone", "all")] : [new Option("Every agent", "")];
    for (const n of names) if (n !== lead) options.push(new Option(n, n));
    pick.replaceChildren(...options);
    pick.value = state.to;
    pick.hidden = !names.length;
    const target = state.to === "all" || (!state.to && !lead) ? "every agent" : state.to || lead;
    input.placeholder = !names.length ? "Message the agent…" : phone.matches ? "Message…" : "Message " + target + "…";
  }
  phone.addEventListener("change", renderTo);
  $("to").onchange = () => { state.to = $("to").value; renderTo(); input.focus(); };
  function applyAgents(agents) {
    const key = JSON.stringify(agents.map((a) => [a.name, a.lead, a.helper, a.seen && Math.floor(Date.parse(a.seen) / 30000)]));
    // Unchanged to the half minute, the rows stay; the times they tick from
    // are the newest still.
    if (key === state.agentKey) { state.agents = agents; return; }
    const shape = (list) => JSON.stringify(list.map((a) => [a.name, !!a.lead, !!a.helper]));
    const reshaped = shape(agents) !== shape(state.agents);
    state.agentKey = key;
    state.agents = agents;
    // Agent admin lives in the ⋯ menu (TODO #1203, d5): the side panel's tabs are TODO and Workspaces.
    $("tabAgents").hidden = true;
    $("tabAgents").textContent = agents.length ? "Agents · " + agents.length : "Agents";
    $("agentsOpen").hidden = !agents.length;
    if (!agents.length && !$("agentsPane").hidden) showPanel("todo");
    $("chatTabs").hidden = !agents.length;
    $("tabMainLabel").textContent = leadName() ? "You & " + leadName() : "You & the agents";
    if (!agents.length) state.tab = "main";
    markTab();
    renderAgents();
    renderTo();
    // Colours, tabs and the owner pickers on the TODO list follow the names
    // and the lead.
    if (reshaped) { renderTodos(false); if (state.ready) rerenderLog(); updateTitle(); }
  }
  function markTab() {
    for (const [id, tab] of [["tabMain", "main"], ["tabTeam", "team"]]) {
      $(id).classList.toggle("active", state.tab === tab);
      $(id).setAttribute("aria-selected", String(state.tab === tab));
      $(id).tabIndex = state.tab === tab ? 0 : -1;
    }
  }
  function setTab(tab) {
    if (state.tab === tab) return;
    state.tab = tab;
    store.set("tab", tab);
    markTab();
    rerenderLog();
    toBottom();
    markRead();
    updateTitle();
  }
  $("tabMain").onclick = () => setTab("main");
  $("tabTeam").onclick = () => setTab("team");
  setInterval(() => { if (state.agents.length) renderAgents(); }, 30000);

  // ---- Workspaces
  function renderRoots() {
    const list = $("rootList");
    list.replaceChildren();
    for (const r of state.roots) {
      const box = make("div", "root");
      box.append(make("div", "root-path", r.path));
      const meta = make("div", "root-meta");
      if (r.isDefault) meta.append(make("span", "tag", "default"));
      if (r.isGitRepo) meta.append(make("span", "tag", "git " + (r.branch || "")));
      if (!r.exists) meta.append(make("span", "tag missing", "missing"));
      meta.append(make("span", "spacer"));
      // From outside the folders are only shown: they are changed at the PC.
      if (!state.remote) {
        const rm = make("button", null, "Remove");
        rm.type = "button";
        let armed = 0;
        rm.onclick = async () => {
          if (Date.now() - armed > 3000) { armed = Date.now(); rm.textContent = "Sure?"; setTimeout(() => { rm.textContent = "Remove"; }, 3000); return; }
          await rootOp({ remove: r.path });
        };
        meta.append(rm);
      }
      box.append(meta);
      list.append(box);
    }
  }
  function applyRoots(roots) {
    const key = JSON.stringify(roots);
    if (key === state.rootKey) return;
    state.rootKey = key;
    state.roots = roots;
    renderRoots();
  }
  async function rootOp(body) {
    const err = $("rootError");
    err.hidden = true;
    try {
      const data = await api("/chat/api/roots", body);
      applyRoots(data.roots || []);
      return true;
    } catch (e) {
      err.textContent = e.message;
      err.hidden = false;
      return false;
    }
  }
  $("rootForm").onsubmit = async (e) => {
    e.preventDefault();
    const v = $("rootInput").value.trim();
    if (v && await rootOp({ add: v })) $("rootInput").value = "";
  };

  // ---- Side panel and theme
  function showPanel(which) {
    for (const [pane, tab, name] of [["todoPane", "tabTodo", "todo"], ["agentsPane", "tabAgents", "agents"], ["rootsPane", "tabRoots", "roots"]]) {
      const on = which === name;
      $(pane).hidden = !on;
      $(tab).classList.toggle("active", on);
      $(tab).setAttribute("aria-selected", String(on));
      $(tab).tabIndex = on ? 0 : -1;
    }
    if (window.matchMedia("(max-width: 900px)").matches) setDrawer(true);
    if (which === "roots") loadPhones();
  }
  function setDrawer(open) {
    $("app").classList.toggle("drawer", open);
    $("panelToggle").setAttribute("aria-expanded", String(open));
  }
  // A tab list is one tab stop, its chosen tab; the arrows, Home and End
  // choose another.
  function tabKeys(list) {
    list.addEventListener("keydown", (e) => {
      const tabs = [...list.querySelectorAll('[role="tab"]')].filter((t) => !t.hidden);
      const at = tabs.indexOf(document.activeElement);
      const next = { ArrowRight: at + 1, ArrowLeft: at - 1, Home: 0, End: tabs.length - 1 }[e.key];
      if (at < 0 || next === undefined) return;
      e.preventDefault();
      const to = tabs[(next + tabs.length) % tabs.length];
      to.focus();
      to.click();
    });
  }
  tabKeys($("chatTabs"));
  tabKeys($("sideTabs"));
  $("tabTodo").onclick = () => showPanel("todo");
  $("tabAgents").onclick = () => showPanel("agents");
  $("tabRoots").onclick = () => showPanel("roots");
  $("panelToggle").onclick = () => setDrawer(!$("app").classList.contains("drawer"));
  $("panelClose").onclick = () => setDrawer(false);
  $("chat").addEventListener("click", () => { if ($("app").classList.contains("drawer")) setDrawer(false); });
  const themes = ["auto", "dark", "light"], themeWord = { auto: "Auto", dark: "Dark", light: "Light" };
  function applyTheme(t) {
    if (t === "auto") delete document.documentElement.dataset.theme;
    else document.documentElement.dataset.theme = t;
    $("theme").textContent = themeWord[t];
    const name = "Theme: " + (t === "auto" ? "follows the system" : t);
    $("theme").title = name + " (click to change)";
    $("theme").setAttribute("aria-label", name);
  }
  let theme = store.get("theme", "auto");
  applyTheme(theme);
  $("theme").onclick = () => { theme = themes[(themes.indexOf(theme) + 1) % themes.length]; store.set("theme", theme); applyTheme(theme); };

  // Clearing deletes every message for every open page: the log starts a new
  // epoch, and each page reloads when its next poll sees it. Two clicks.
  let clearArmed = 0;
  const clearGlyph = $("clear").innerHTML;
  $("clear").onclick = async () => {
    const btn = $("clear");
    if (Date.now() - clearArmed > 3000) {
      clearArmed = Date.now();
      btn.textContent = "Delete all?";
      btn.setAttribute("aria-label", "Delete all? Press again to clear the chat");
      btn.classList.add("armed");
      setTimeout(() => { btn.innerHTML = clearGlyph; btn.setAttribute("aria-label", "Clear the chat"); btn.classList.remove("armed"); }, 3000);
      return;
    }
    try { await api("/chat/api/clear", {}); location.reload(); } catch (e) { toast("Not cleared: " + e.message); }
  };

  // ---- The day (TODO #373): the user stops it here; new runs are held, the
  // agents save their notes and sign off, and the lead's hand-off is pinned
  // over the chat with a copy button. Asked twice; Enter answers neither.
  const dayAsk = [
    { title: "Stop for today", yes: "Stop…", text: "New slot runs are held; the running ones finish. Every agent is told to put what matters in its items' notes, report to the lead and sign off; then the lead writes the hand-off for tomorrow." },
    { title: "Really stop for today?", yes: "Yes, stop for today", text: "The agents sign off and lose their context. Tomorrow's agents take their names back, items and all, with join any." },
  ];
  let dayStep = 0;
  function askDay(step) {
    dayStep = step;
    const a = dayAsk[step];
    $("dayDialogTitle").textContent = a.title;
    $("dayDialogText").textContent = a.text;
    $("dayYes").textContent = a.yes;
    // The second step's answer is the one that ends the day: filled (TODO #444).
    $("dayYes").classList.toggle("solid", step === 1);
    if (!$("dayDialog").open) $("dayDialog").showModal();
    $("dayDialogText").focus();
  }
  async function dayOp(op) {
    try {
      const data = await api("/chat/api/day", { op });
      applyDay(data.day || null);
    } catch (e) { toast("Not changed: " + e.message); }
  }
  $("dayStop").onclick = () => askDay(0);
  $("dayYes").onclick = () => {
    if (dayStep === 0) { askDay(1); return; }
    $("dayDialog").close();
    dayOp("stop");
  };
  $("dayNo").onclick = () => $("dayDialog").close();
  $("dayDialogClose").onclick = () => $("dayDialog").close();
  $("dayResume").onclick = () => dayOp("resume");
  $("handoffCopy").onclick = () => { if (state.day && state.day.handoff) copy(state.day.handoff); };
  $("handoffShow").onclick = () => {
    const d = state.day;
    if (!d || !d.handoff) return;
    $("msgDialogTitle").textContent = "Hand-off · " + new Date(d.handoffAt).toLocaleString();
    const body = $("msgDialogBody");
    try { body.innerHTML = md(d.handoff); } catch (e) { body.textContent = d.handoff; }
    $("msgDialog").showModal();
  };
  function applyDay(day) {
    const key = JSON.stringify(day);
    if (key === state.dayKey) return;
    state.dayKey = key;
    state.day = day;
    const stopped = !!(day && day.stopped);
    $("dayStop").hidden = stopped || state.remote;
    $("dayResume").hidden = !stopped || state.remote;
    $("day").hidden = !day;
    $("handoffShow").hidden = $("handoffCopy").hidden = !(day && day.handoff);
    if (day) {
      const line = dayLine(day, leadName());
      $("dayText").textContent = line.text;
      $("dayText").title = line.title;
    }
    renderAgents();
    drawActivity(); // the chips of who signed off say so
  }

  // ---- Network
  function apply(data, notify) {
    if (state.epoch && data.epoch !== state.epoch) { location.reload(); return; }
    state.epoch = data.epoch;
    state.v = data.v;
    state.skew = Date.parse(data.now) - Date.now();
    const marksChanged = JSON.stringify(state.marks) !== JSON.stringify(data.marks) ||
      JSON.stringify(state.ackedBy) !== JSON.stringify(data.ackedBy || {});
    state.marks = data.marks;
    state.ackedBy = data.ackedBy || {};
    state.activity = data.activity;
    // Agents first: messages take their colours.
    applyAgents(data.agents || []);
    applyDay(data.day || null);
    addMessages(data.messages || [], notify);
    dropMessages(data.retracted || []);
    // A log with nothing in it (new, or just cleared) shows the welcome text.
    $("empty").hidden = state.msgs.size > 0 || state.searching;
    applyTodos(data.todos || [], false);
    applyRoots(data.roots || []);
    if (marksChanged) refreshTicks();
    updateTitle();
    drawActivity();
    markRead();
  }
  function setConn(ok, text) {
    const c = $("conn");
    c.className = "pill " + (ok ? "ok" : "bad");
    c.textContent = text;
    // Out of reach, the chips stand still at the last answer, dimmed: the
    // failure is seen up to a poll's wait and margin after it (TODO #587).
    if (ok) { state.heardAt = now(); state.lostAt = 0; }
    else if (!state.lostAt) state.lostAt = state.heardAt || now();
    c.title = ok ? "" : "No news from the server since " + clock(state.lostAt);
    $("activity").classList.toggle("stale", !ok);
    $("now").classList.toggle("stale", !ok);
  }
  // The server answers a poll within the wait it is given. One that takes
  // much longer hangs on a connection gone dead (a tunnel hiccup): with no
  // error the page said "connected" for minutes while nothing came, so it is
  // given up and made again. Back from a failure the first poll does not
  // wait: the page says at once that it is back, with what it missed
  // (TODO #587).
  const pollWait = 25, pollGrace = 15000, bodyGrace = 60000;
  async function loop() {
    for (;;) {
      const init = !state.ready;
      let data, failed = "";
      const ctl = new AbortController();
      const wait = init || state.lostAt ? 0 : pollWait;
      let timer = setTimeout(() => ctl.abort(), wait * 1000 + pollGrace);
      try {
        const url = init ? "/chat/api/poll?init=1" : "/chat/api/poll?after=" + state.lastId + "&v=" + state.v + "&wait=" + wait;
        const r = await fetch(url, { cache: "no-store", signal: ctl.signal });
        // Its headers came, so the connection is alive. The body gets a
        // time of its own: the first answer is a few hundred KB, slow on a
        // phone's link, and was given up and asked again for ever (Circe).
        clearTimeout(timer);
        timer = setTimeout(() => ctl.abort(), bodyGrace);
        // Signed out from outside (the session ended, or another password):
        // the poll stops until the sign-in starts it again.
        if (r.status === 401 && state.remote) { showSignIn(); return; }
        if (!r.ok) throw new Error(await r.text());
        data = await r.json();
      } catch (e) {
        failed = ctl.signal.aborted ? "no answer from the server, retrying…" : "server unreachable, retrying…";
      } finally {
        clearTimeout(timer);
      }
      if (failed) {
        setConn(false, failed);
        await new Promise((res) => setTimeout(res, 3000));
        continue;
      }
      try {
        if (init) { state.more = !!data.more; $("older").hidden = !data.more; }
        apply(data, !init);
        if (init) { state.ready = true; rerenderLog(); toBottom(); }
        setConn(true, "connected");
      } catch (e) {
        // The server answered and showing the answer failed: "unreachable"
        // would send the user looking at the wrong thing.
        console.error(e);
        setConn(false, "page error, retrying…");
        await new Promise((res) => setTimeout(res, 3000));
      }
    }
  }
  $("older").onclick = async () => {
    const r = await fetch("/chat/api/history?limit=100&before=" + state.oldestId, { cache: "no-store" });
    if (!r.ok) return;
    const data = await r.json();
    const before = scrollEl.scrollHeight;
    for (const m of data.messages) { state.msgs.set(m.id, m); state.oldestId = Math.min(state.oldestId || m.id, m.id); }
    rerenderLog();
    scrollEl.scrollTop += scrollEl.scrollHeight - before;
    state.more = !!data.more;
    $("older").hidden = !data.more;
  };
  $("jump").onclick = toBottom;
  scrollEl.addEventListener("scroll", () => { if (nearBottom()) { state.unseenBelow = 0; $("jump").hidden = true; } });

  // ---- Composer
  function setQuote(text) {
    state.quote = text;
    $("quoteText").textContent = text.replace(/\s+/g, " ").slice(0, 200);
    $("quote").hidden = !text;
    input.focus();
  }
  $("quoteClear").onclick = () => setQuote("");
  async function send(asTodo) {
    let text = input.value;
    const images = state.attachments.map((a) => a.name);
    if ((!text.trim() && !images.length) || sendBtn.disabled) return;
    if (state.attachments.some((a) => a.busy)) { toast("Wait a moment: an image is still uploading"); return; }
    if (asTodo && images.length) { toast("Images go with a message, not a TODO item"); return; }
    // "@Name " at the start sends it to that agent alone.
    let to = state.to;
    const at = text.match(/^@(\S+)\s+/);
    const named = at && state.agents.find((a) => a.name.toLowerCase() === at[1].toLowerCase() || a.name.replace(/\s+/g, "").toLowerCase() === at[1].toLowerCase());
    if (named) { to = named.name; text = text.slice(at[0].length); }
    else if (at && at[1].toLowerCase() === "all" && rooms()) { to = "all"; text = text.slice(at[0].length); }
    if (state.quote) {
      // A message opens with the quote; a TODO item keeps it in its note.
      const quoted = state.quote.split("\n").map((l) => "> " + l).join("\n");
      text = asTodo ? text + "\n\n" + quoted : quoted + "\n\n" + text;
    }
    sendBtn.disabled = true;
    try {
      const data = await api("/chat/api/send", { text, asTodo: !!asTodo, to, images });
      for (const a of state.attachments) URL.revokeObjectURL(a.url);
      state.attachments = [];
      drawAttachments();
      input.value = "";
      store.set("draft", "");
      setQuote("");
      grow();
      if (data.message) addMessages([data.message], false);
      if (data.todo) { toast("Added TODO #" + data.todo.id); state.flash.add(data.todo.id); }
      const divider = logEl.querySelector(".unread-line");
      if (divider) divider.remove();
    } catch (e) {
      toast("Not sent: " + e.message);
    }
    sendBtn.disabled = false;
    input.focus();
  }
  // ---- Images: pasted, dropped or picked; scaled down here, uploaded at once,
  // sent with the message.
  const maxSide = 1600, keepAsIs = 1536 * 1024;
  async function prepare(file) {
    const plain = ["image/png", "image/jpeg", "image/gif"].includes(file.type);
    const bitmap = await createImageBitmap(file);
    const scale = Math.min(1, maxSide / Math.max(bitmap.width, bitmap.height));
    if (scale === 1 && plain && file.size <= keepAsIs) { bitmap.close(); return file; }
    const canvas = make("canvas");
    canvas.width = Math.max(1, Math.round(bitmap.width * scale));
    canvas.height = Math.max(1, Math.round(bitmap.height * scale));
    canvas.getContext("2d").drawImage(bitmap, 0, 0, canvas.width, canvas.height);
    bitmap.close();
    const encode = (type, quality) => new Promise((done) => canvas.toBlob(done, type, quality));
    let blob = await encode("image/png");
    if (!blob || blob.size > keepAsIs) blob = await encode("image/jpeg", 0.88);
    if (!blob) throw new Error("the browser could not encode it");
    return blob;
  }
  async function attach(files) {
    for (const file of files) {
      if (!file.type.startsWith("image/")) { toast("Only images can be attached"); continue; }
      if (state.attachments.length >= 6) { toast("At most 6 images go with one message"); break; }
      const entry = { name: "", url: URL.createObjectURL(file), busy: true };
      state.attachments.push(entry);
      drawAttachments();
      try {
        const blob = await prepare(file);
        const r = await fetch("/chat/api/image", { method: "POST", headers: { "Content-Type": blob.type || "image/png", "X-Chat": "1" }, body: blob });
        if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
        entry.name = (await r.json()).image.name;
        entry.busy = false;
      } catch (e) {
        toast("Image not attached: " + e.message);
        state.attachments = state.attachments.filter((a) => a !== entry);
        URL.revokeObjectURL(entry.url);
      }
      drawAttachments();
    }
  }
  function drawAttachments() {
    const box = $("attachments");
    box.replaceChildren();
    for (const a of state.attachments) {
      const item = make("div", "attachment" + (a.busy ? " busy" : ""));
      const img = make("img");
      img.src = a.url;
      img.alt = "";
      const rm = make("button", null, "×");
      rm.type = "button";
      rm.title = "Leave it out";
      rm.setAttribute("aria-label", "Leave the image out");
      rm.onclick = () => { state.attachments = state.attachments.filter((x) => x !== a); URL.revokeObjectURL(a.url); drawAttachments(); };
      item.append(img, rm);
      box.append(item);
    }
    box.hidden = !state.attachments.length;
  }
  const imageFiles = (list) => [...(list || [])].filter((f) => f.type && f.type.startsWith("image/"));
  $("attach").onclick = () => $("attachFile").click();
  $("attachFile").onchange = () => { attach(imageFiles($("attachFile").files)); $("attachFile").value = ""; };
  document.addEventListener("paste", (e) => {
    const typing = document.activeElement !== input && /^(INPUT|TEXTAREA)$/.test(document.activeElement.tagName);
    const files = imageFiles(e.clipboardData && e.clipboardData.files);
    if (typing || !files.length) return;
    e.preventDefault();
    attach(files);
    input.focus();
  });
  const row = $("composeRow");
  row.addEventListener("dragover", (e) => { if ([...e.dataTransfer.types].includes("Files")) { e.preventDefault(); row.classList.add("drop"); } });
  row.addEventListener("dragleave", () => row.classList.remove("drop"));
  row.addEventListener("drop", (e) => { e.preventDefault(); row.classList.remove("drop"); attach(imageFiles(e.dataTransfer.files)); });
  function grow() { input.style.height = "auto"; input.style.height = Math.min(input.scrollHeight + 2, window.innerHeight * 0.4) + "px"; }
  $("composer").onsubmit = (e) => { e.preventDefault(); send(false); };
  // The pin button and Ctrl+Enter ask first too (Zeus #9813, TODO #462).
  const sendAsTodo = () => (input.value.trim() ? confirmTodo(input.value, () => send(true)) : send(true));
  $("sendTodo").onclick = sendAsTodo;
  input.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.isComposing) return;
    if (e.ctrlKey || e.metaKey) { e.preventDefault(); sendAsTodo(); }
    else if (!e.shiftKey) { e.preventDefault(); send(false); }
  });
  input.addEventListener("input", () => { grow(); store.set("draft", input.value); });
  document.addEventListener("keydown", (e) => {
    const typing = /^(INPUT|TEXTAREA)$/.test(document.activeElement.tagName);
    if (e.key === "/" && !typing) { e.preventDefault(); input.focus(); }
    if (e.key === "Escape" && $("app").classList.contains("drawer")) setDrawer(false);
  });
  window.addEventListener("focus", markRead);
  document.addEventListener("visibilitychange", markRead);

  // ---- Signing in from outside (through the tunnel, with the password set at
  // the PC). At the PC no one signs in; from outside the page shows the sign-in
  // until the server takes the password, and hides what is done at the PC.
  async function start() {
    let s = { remote: false, signedIn: true, code: false };
    try {
      const r = await fetch("/chat/api/session", { cache: "no-store" });
      if (r.ok) s = await r.json();
    } catch (e) { /* the poll says the server is unreachable */ }
    state.remote = !!s.remote;
    state.code = !!s.code;
    $("signout").hidden = !state.remote;
    $("clear").hidden = state.remote;
    $("rootForm").hidden = state.remote;
    if (state.remote && !s.signedIn) { showSignIn(); return; }
    $("signin").hidden = true;
    $("app").hidden = false;
    loop();
  }
  function showSignIn() {
    $("app").hidden = true;
    $("signin").hidden = false;
    $("signinCode").hidden = $("signinCodeLabel").hidden = !state.code;
    $("signinCode").required = state.code;
    $("signinPassword").focus();
  }
  $("signinForm").onsubmit = async (e) => {
    e.preventDefault();
    const err = $("signinError"), button = $("signinButton");
    err.hidden = true;
    button.disabled = true;
    try {
      const r = await post("/chat/api/login", { password: $("signinPassword").value, code: $("signinCode").value });
      if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
      $("signinPassword").value = "";
      $("signinCode").value = "";
      state.ready = false;
      start();
    } catch (ex) {
      err.textContent = ex.message;
      err.hidden = false;
    } finally {
      button.disabled = false;
    }
  };
  $("signout").onclick = async () => {
    try { await post("/chat/api/logout", {}); } finally { location.reload(); }
  };
  // At the PC: the phones signed in from outside, each with a way to sign it out.
  async function loadPhones() {
    if (state.remote) return;
    const at = (t) => new Date(t).toLocaleString([], { dateStyle: "short", timeStyle: "short" });
    let data;
    try {
      const r = await fetch("/chat/api/sessions", { cache: "no-store" });
      if (!r.ok) return;
      data = await r.json();
    } catch (e) { return; }
    $("phones").hidden = false;
    const sessions = data.sessions || [];
    // The local network only, never the tunnel (TODO #1001).
    $("phoneNote").textContent = !data.password
      ? "Off: the chat is served to this machine only. To use it from a phone on your home Wi-Fi, set a password in a terminal (mcp-coder config chat-password), then mcp-coder config set chat.lan on"
      : (data.urls && data.urls.length ? "From a phone on this network: " + data.urls.join(" or ") + ". " : "Not open on the local network (mcp-coder config set chat.lan on; the network must be Private). ")
        + (data.certificate ? "The certificate's SHA-256, to compare on the phone once: " + data.certificate + ". " : "")
        + (data.code ? "A code from the authenticator app is asked as well." : "The password alone signs in (mcp-coder config chat-totp on asks a code as well).");
    $("phoneLocked").hidden = !data.locked;
    $("passwordCurrentRow").hidden = !data.password;
    $("passwordSave").textContent = data.password ? "Change the chat password" : "Set the chat password";
    if (data.locked) $("phoneLockedNote").textContent = "Signing in from a phone is off since " + at(data.locked) + ": 20 wrong passwords within an hour.";
    const list = $("phoneList");
    list.replaceChildren();
    for (const s of sessions) {
      const box = make("div", "root");
      box.append(make("div", "root-path", s.browser + " · " + s.ip));
      const meta = make("div", "root-meta");
      meta.append(make("span", null, "since " + at(s.created) + " · last " + at(s.lastSeen)));
      meta.append(make("span", "spacer"));
      const end = make("button", null, "Sign out");
      end.type = "button";
      end.onclick = async () => { try { await api("/chat/api/sessions", { end: s.id }); } catch (ex) { toast(ex.message); } loadPhones(); };
      meta.append(end);
      box.append(meta);
      list.append(box);
    }
    $("phoneEndAll").hidden = sessions.length < 2;
  }
  $("phoneEndAll").onclick = async () => { try { await api("/chat/api/sessions", { end: "all" }); } catch (ex) { toast(ex.message); } loadPhones(); };
  // The chat password from the page, at the PC only; a change needs the
  // current one and signs every phone out (TODO #1001).
  $("passwordForm").onsubmit = async (e) => {
    e.preventDefault();
    try {
      await api("/chat/api/password", { current: $("passwordCurrent").value, new: $("passwordNew").value });
      toast("Chat password saved: every phone was signed out");
    } catch (ex) { toast(ex.message); }
    $("passwordCurrent").value = "";
    $("passwordNew").value = "";
    loadPhones();
  };
  $("phoneReopen").onclick = async () => { try { await api("/chat/api/sessions", { reopen: true }); } catch (ex) { toast(ex.message); } loadPhones(); };

  input.value = store.get("draft", "");
  grow();
  setupNotify();
  input.focus();
  start();
})();
