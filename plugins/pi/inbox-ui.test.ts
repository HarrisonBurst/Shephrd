import { strict as assert } from "node:assert";
import { test } from "node:test";
import { createInboxUI, registerInboxShortcut, type Notice } from "./inbox-ui.ts";

const result: Notice = {
  id: 42, rev: "r7", task: "t_1", kind: "result", open: false, event: "task.result", request: 3, pending: true,
  created: "2026-12-12T12:00:00Z", milestone: "completion",
  summary: "SSH investigation complete", unread: true, detail: "Port 443 verified", read: false,
};
const approval: Notice = {
  id: 43, rev: "a", task: "t_2", kind: "decision", event: "task.question", request: 3, pending: true,
  created: "2026-12-12T12:00:00Z", open: true,
  question: 9, decision: "awaiting_you", unread: false, summary: "Maintain fork?", options: ["yes", "no"], recommendation: "no", read: false,
};
const snapshot = (...items: Notice[]) => ({ version: 1 as const, working: 3, items });

function harness(receipt = async () => true, bold = (s: string) => s) {
  const marks: unknown[] = [];
  let widget: any;
  let overlay: any;
  let shortcut: any;
  const foreground = Object.freeze({ draft: "release pipe", cursor: 7, scroll: 45, streaming: true });
  const tui = { terminal: { rows: 24 }, requestRender() {} };
  const keys = { matches: (key: string, action: string) => action === `tui.select.${key}` };
  const ctx = {
    mode: "tui" as const,
    ui: {
      setWidget(name: string, factory: any) {
        assert.equal(name, "shephrd-inbox");
        if (factory) assert.equal(widget, undefined);
        widget = factory?.(tui);
      },
      custom(factory: any, options: any) {
        assert.equal(options.overlay, true);
        assert.equal(overlay, undefined);
        return new Promise<void>(resolve => {
          overlay = factory(tui, { fg: (_: string, s: string) => s, bold }, keys, () => { overlay = undefined; resolve(); });
        });
      },
    } as any,
  };
  const view = createInboxUI(ctx, {
    matchesKey: (data, key) => data === key,
    visibleWidth: (s: string) => s.length,
    truncateToWidth: (text, width) => text.slice(0, width),
    wrapTextWithAnsi: (text, width) => text.match(new RegExp(`.{1,${width}}`, "gu")) ?? [],
  }, mark => { marks.push(mark); return receipt(); })!;
  registerInboxShortcut({ registerShortcut(key, options) {
    assert.equal(key, "f6");
    shortcut = options.handler;
  } }, () => view);
  return {
    ...view, marks, tui,
    focus: () => overlay ? "overlay" : foreground,
    open: () => { void shortcut(ctx); },
    press: (key: string) => overlay.handleInput(key),
    screen: (width = 100) => overlay.render(width).join("\n"),
    line(width = 100) {
      const lines = widget.render(width);
      assert.equal(lines.length, 1);
      return lines[0];
    },
  };
}

test("oldest uses elapsed whole minutes and at most two adjacent units", t => {
  const now = Date.parse(approval.created);
  t.mock.timers.enable({ apis: ["Date"], now });
  const h = harness();
  t.after(h.dispose);
  for (const [minutes, age] of [
    [-1, "now"], [0.99, "now"], [1, "1min"], [59, "59min"], [60, "1h"], [61, "1h 1min"],
    [1439, "23h 59min"], [1440, "1d"], [1561, "1d 2h"], [10079, "6d 23h"],
    [10080, "1w"], [9 * 1440 + 60, "1w 2d"], [365 * 1440, "52w 1d"],
  ] as const) {
    const created = new Date(now - minutes * 60000).toISOString();
    h.replace(snapshot({ ...approval, id: 44, created }, approval));
    assert.ok(h.line().includes(`oldest ${age} ·`), h.line());
  }
});

test("rows and details omit task labels but retain context and authored references", t => {
  t.mock.timers.enable({ apis: ["Date"], now: Date.parse(result.created) + 61 * 60000 });
  const h = harness();
  t.after(h.dispose);
  h.replace(snapshot({ ...result, task: "t_458", urgent: true, closed: true, decision: "answered", summary: "See t_123" }));
  h.open();
  assert.match(h.screen(), /new +1h 1min +URGENT · closed · answered · See t_123/);
  assert.doesNotMatch(h.screen(), /t_458/);
  h.press("confirm");
  assert.match(h.screen(), /Unread updates · URGENT · closed · answered · 1h 1min.*See t_123/s);
  assert.doesNotMatch(h.screen(), /t_458/);
});

test("routine closure disappears from rows and details without losing warnings", t => {
  const h = harness();
  t.after(h.dispose);
  h.replace(snapshot({ ...result, summary: "Merged so we can close g_3458", detail: "Warning: do not revoke g_12." }));
  h.open();
  assert.match(h.screen(), /Merged +│/);
  h.press("confirm");
  assert.match(h.screen(), /Merged +│.*Warning: do not revoke g_12/s);
});

test("leave conditions, questions and choices intact", t => {
  const summary = "Merged so we can close g_3458";
  for (const item of [
    { ...result, summary: summary + " if tests pass." },
    { ...result, summary: summary + "?" },
    { ...result, summary, urgent: true },
    { ...result, summary, options: ["Revoke", "Keep"] },
    { ...approval, summary },
  ]) {
    const h = harness();
    t.after(h.dispose);
    h.replace(snapshot(Object.freeze(item)));
    h.open();
    assert.ok(h.screen().includes(item.summary));
    h.press("confirm");
    assert.ok(h.screen().includes(item.summary));
  }
});

test("completion while typing/streaming replaces one line only, without replay, digest or model", t => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"], now: Date.parse("2026-12-12T12:12:00Z") });
  const h = harness();
  const editor = h.focus();
  h.setUnlocked(true);
  h.replace(snapshot(approval));
  h.replace(snapshot(approval, result));
  assert.match(h.line(), /1 awaiting you · oldest 12min.*SSH investigation complete/);
  assert.equal(h.focus(), editor);
  t.mock.timers.tick(4999);
  h.replace(snapshot(approval, result));
  assert.match(h.line(), /SSH/);
  t.mock.timers.tick(1);
  assert.match(h.line(), /3 running roots · 1 unread/);
  t.mock.timers.tick(60000);
  assert.match(h.line(), /oldest 13min/);
  h.replace(snapshot({ ...result, rev: "r8" }), true);
  assert.match(h.line(), /0 awaiting you.*1 unread/);
  assert.equal(h.focus(), editor);
  assert.deepEqual(h.marks, []);
});

test("F6 groups, read-only actions and replacement preserve decisions until resolved", () => {
  const h = harness();
  const editor = h.focus();
  h.setUnlocked(true);
  const recent = { ...result, id: 2, unread: false, read: true, summary: "Earlier" };
  h.replace(snapshot(recent, result, approval));
  h.open();
  h.open();
  assert.match(h.screen(), /Awaiting you.*Maintain fork.*Unread.*SSH.*Recent/s);
  assert.doesNotMatch(h.screen(), /Earlier/);
  assert.deepEqual(h.marks, []);
  h.press("confirm");
  assert.match(h.screen(), /Option: yes.*Option: no.*Recommendation: no/s);
  assert.deepEqual(h.marks, [{ id: 43, rev: "a" }]);
  h.replace(snapshot(result, { ...approval, pending: false, read: true }));
  h.press("cancel");
  assert.match(h.screen(), /Awaiting you.*\n│ > read.*Maintain fork/);
  h.press("down");
  h.press("down");
  assert.match(h.screen(), /> new.*SSH/);
  h.press("r");
  assert.match(h.screen(), /> new.*SSH/);
  h.replace(snapshot({ ...result, unread: false, read: true }, { ...approval, read: true, open: false }));
  assert.doesNotMatch(h.screen(), /Awaiting you|Unread/);
  h.press("confirm");
  h.screen();
  h.press("down");
  assert.match(h.screen(), /> read.*SSH/);
  h.press("confirm");
  assert.match(h.screen(), /Port 443/);
  h.press("cancel");
  h.press("cancel");
  assert.equal(h.focus(), editor);
  assert.deepEqual(h.marks, [{ id: 43, rev: "a" }, { id: 42, rev: "r7" }]);
});

test("never mark a replacement sight unseen or keep revised details open", () => {
  const h = harness();
  h.setUnlocked(true);
  h.replace(snapshot(result));
  h.open();
  h.screen();
  h.replace(snapshot({ ...result, rev: "r8" }), true);
  h.press("r");
  assert.deepEqual(h.marks, []);
  h.screen();
  h.press("confirm");
  assert.match(h.screen(), /Port 443/);
  h.replace(snapshot(result), true);
  assert.doesNotMatch(h.screen(), /Port 443/);
  h.replace(snapshot());
  assert.match(h.screen(), /empty/);
  assert.deepEqual(h.marks, [{ id: 42, rev: "r8" }]);
  h.dispose();
});

test("unknown allows explicit details but only confirmed unlock allows previews", () => {
  const h = harness();
  const editor = h.focus();
  h.replace(snapshot());
  h.replace(snapshot(result));
  h.open();
  assert.match(h.screen(), /SSH/);
  assert.deepEqual(h.marks, []);
  h.press("confirm");
  assert.match(h.screen(), /Port 443/);
  h.press("cancel");
  h.press("cancel");
  assert.equal(h.focus(), editor);
  h.setUnlocked(true);
  assert.doesNotMatch(h.line(), /SSH/);
  h.replace(snapshot({ ...result, rev: "r8", summary: "secret\n\x1b[31m" }));
  assert.match(h.line(), /secret/);
  assert.doesNotMatch(h.line(), /[\n\x1b]/);
  h.open();
  assert.doesNotMatch(h.screen(), /\x1b/);
  h.setUnlocked(false);
  assert.equal(h.focus(), editor);
  assert.doesNotMatch(h.line(), /secret/);
  h.dispose();
  h.open();
  assert.equal(h.focus(), editor);
});

test("only requested milestones preview, never routine history or mere blocking", () => {
  const h = harness();
  h.setUnlocked(true);
  h.replace(snapshot());
  const routine = ["retry", "intermediate", "progress", "cleanup", "blocked"].map((event, id): Notice =>
    ({ ...result, event, kind: event === "blocked" ? "blocker" : "update", id, milestone: undefined }));
  h.replace(snapshot(...routine));
  assert.doesNotMatch(h.line(), /URGENT|SSH/);
  const opened = { ...result, id: 7, summary: "PR opened", milestone: "requested" as const };
  h.replace(snapshot(opened));
  assert.match(h.line(), /PR opened/);
  h.replace(snapshot(opened, { ...result, summary: "PR merged" }));
  assert.match(h.line(), /PR merged/);
  h.replace(snapshot({ ...opened, id: 8, summary: "Cleanup requested and done" }));
  assert.match(h.line(), /Cleanup requested/);
  h.dispose();
});

test("request preferences cross tasks, never hide urgency/approval or leak to next request", () => {
  for (const preference of ["completion", "updates", "intervention", "background", "summary"] as const) {
    const h = harness();
    h.setUnlocked(true);
    h.replace(snapshot());
    const prefs = new Map([[3, preference]]);
    const decision = { ...approval, urgent: true, read: true };
    h.replace(snapshot(decision, { ...result, task: "child", milestone: "requested" }), false, prefs);
    assert.equal(h.line().includes("SSH"), preference === "updates");
    h.replace(snapshot(decision, { ...result, rev: "final" }), false, prefs);
    assert.equal(h.line().includes("SSH"), preference === "completion" || preference === "updates");
    assert.match(h.line(), /URGENT.*1 awaiting you/);
    h.open();
    assert.match(h.screen(), /Awaiting you.*URGENT.*SSH/s);
    h.replace(snapshot({ ...result, id: 55, request: 4 }), false, prefs);
    assert.match(h.line(), /SSH/);
    h.dispose();
  }
});

test("only escalations count; backlog stays visible without preview or unread", () => {
  const h = harness();
  h.setUnlocked(true);
  h.replace(snapshot(), true);
  h.replace(snapshot({ ...result, unread: false }, { ...approval, decision: "waiting_main", closed: true, unread: true }));
  assert.equal(h.line(), "0 awaiting you · 3 running roots · 0 unread · F6 inbox");
  h.open();
  assert.match(h.screen(), /> .+ Waiting on main.*Recent/s);
  assert.doesNotMatch(h.screen(), /Maintain fork|SSH/);
  h.press("r");
  h.press("confirm");
  assert.match(h.screen(), /Waiting on main.*closed.*Maintain fork.*Recent/s);
  h.press("down");
  h.press("down");
  assert.match(h.screen(), /> .+ Recent/);
  h.press("confirm");
  assert.match(h.screen(), /Recent.*SSH/s);
  assert.deepEqual(h.marks, []);
  h.replace(snapshot({ ...result, rev: "older", unread: undefined }));
  assert.match(h.line(), /\? unread/);
  assert.match(h.screen(), /Recent.*SSH/s);
  h.dispose();
});

test("F6 prioritizes unread over backlog, resets folds and requires a fresh rendered selection", () => {
  const h = harness();
  const backlog = Array.from({ length: 84 }, (_, i): Notice =>
    ({ ...approval, id: 100 + i, decision: "waiting_main" }));
  h.replace({ ...snapshot(...backlog, result), active_trees: 0, unknown_trees: 4 });
  assert.equal(h.line(), "0 awaiting you · 0 working · 1 unread · F6 inbox");
  h.open();
  h.press("r");
  assert.match(h.screen(), /Unread.*> new.*SSH.*Waiting on main \(84\).*Enter toggle/s);
  h.press("up");
  h.press("down");
  h.press("confirm");
  h.press("up");
  h.screen();
  h.press("confirm");
  assert.doesNotMatch(h.screen(), /SSH/);
  h.press("down");
  h.screen();
  h.press("confirm");
  assert.match(h.screen(), /Maintain fork/);
  h.press("down");
  h.screen();
  h.replace(snapshot(result, ...backlog.slice().reverse()));
  h.press("r");
  assert.match(h.screen(), /> .*Maintain fork/);
  assert.deepEqual(h.marks, []);
  h.press("r");
  assert.deepEqual(h.marks, [{ id: 100, rev: "a" }]);
  h.replace(snapshot());
  assert.match(h.screen(), /Inbox empty/);
  h.press("confirm");
  h.press("cancel");
  h.replace(snapshot(...backlog, result));
  h.open();
  assert.match(h.screen(), /> new.*SSH/);
  assert.doesNotMatch(h.screen(), /Maintain fork/);
  h.dispose();
});

test("V1 baseline and disconnect reset", () => {
  const h = harness();
  const editor = h.focus();
  h.setUnlocked(true);
  const item: Notice = {
    id: 42, rev: "r7", kind: "decision", task: "t_1", summary: "Approve?", read: false,
    pending: true, open: true, created: "2026-12-12T12:00:00Z", event: "task.question", request: 3,
  };
  h.replace({ version: 1, working: 1, items: [item] }, true);
  assert.match(h.line(), /\? awaiting you.*1 running roots.*\? unread/);
  h.open();
  assert.match(h.screen(), /Questions.*Approve/s);
  h.reset();
  assert.equal(h.focus(), editor);
  assert.doesNotMatch(h.line(), /Approve|1 awaiting/);
  h.replace({ ...snapshot(result), active_trees: 1, unknown_trees: 2 }, true);
  h.setUnlocked(true);
  assert.match(h.line(), /1 working · 1 unread · F6 inbox/);
  assert.ok(h.line(22).length <= 22);
  assert.doesNotMatch(h.line(), /SSH/);
  assert.deepEqual(h.marks, []);
  h.dispose();
});

test("framed leads, literal detail and adjacent focus survive delayed snapshots", async () => {
  const h = harness();
  const blocked = { ...result, kind: "blocker" as const, summary: "## **Build held**. More here\r\n\r\n- second\x1b[31m" };
  const next = { ...result, id: 44 };
  h.replace(snapshot(approval, blocked, next));
  h.open();
  const list = h.screen(60);
  assert.match(list, /Unread updates.*Blocker · Build held\./s);
  assert.doesNotMatch(list, /More here/);
  h.press("j");
  h.press("j");
  h.press("r");
  assert.deepEqual(h.marks, []);
  h.screen(60);
  h.press("r");
  h.press("r");
  assert.match(h.screen(60), /Marking read/);
  await new Promise(resolve => setImmediate(resolve));
  assert.match(h.screen(60), /> new.*awaiting snapshot/s);
  h.press("confirm");
  const detail = h.screen(60);
  assert.equal(detail.split("\n").length, list.split("\n").length);
  assert.ok(detail.split("\n").every((line: string) => line.length === 60));
  assert.match(detail, /More here.*\n│ +│\n│ - second/);
  assert.doesNotMatch(detail, /\x1b/);
  assert.equal(h.marks.length, 1);
  h.replace(snapshot(approval, { ...blocked, unread: false, read: true }, next));
  h.press("cancel");
  h.press("r");
  assert.equal(h.marks.length, 1);
  assert.match(h.screen(60), /> new.*SSH/);
  h.press("k");
  assert.match(h.screen(60), /> .*Unread updates/);
  h.dispose();
});

test("failed read allows manual retry and a late receipt cannot affect a replacement", async () => {
  let reply!: (ok: boolean) => void;
  const h = harness(() => new Promise(resolve => { reply = resolve; }));
  h.replace(snapshot(result));
  h.open();
  h.screen();
  h.press("r");
  reply(false);
  await new Promise(resolve => setImmediate(resolve));
  assert.match(h.screen(), /Read not confirmed/);
  h.press("r");
  assert.equal(h.marks.length, 2);
  h.replace(snapshot({ ...result, rev: "r8" }));
  reply(true);
  await new Promise(resolve => setImmediate(resolve));
  assert.doesNotMatch(h.screen(), /Marking|confirmed/);
  h.dispose();
});

test("detail emphasizes one literal lead line and generated labels only", () => {
  const emphasized: string[] = [];
  const h = harness(undefined, s => { emphasized.push(s); return s; });
  h.replace(snapshot({ ...approval, summary: "\n## Ask 東京\n**literal**\x1b[31m" }));
  h.open();
  h.screen();
  h.press("confirm");
  emphasized.length = 0;
  const detail = h.screen();
  assert.match(detail, /## Ask 東京.*\*\*literal\*\*/s);
  assert.doesNotMatch(detail, /\x1b/);
  assert.deepEqual(emphasized.slice(0, -1), ["## Ask 東京", "Option:", "Option:", "Recommendation:"]);
  h.replace(snapshot({ ...approval, summary: "a".repeat(150) }));
  emphasized.length = 0;
  h.screen(44);
  assert.deepEqual(emphasized.filter(s => s.startsWith("a")), ["a".repeat(40)]);
  h.dispose();
});

test("bounded navigation and detail scrolling on resize", () => {
  const h = harness();
  h.setUnlocked(true);
  h.replace(snapshot(...Array.from({ length: 30 }, (_, id) => ({ ...result, id, summary: `Update ${id}: ${result.summary}` }))));
  h.open();
  h.tui.terminal.rows = 8;
  h.screen(25);
  for (let i = 0; i < 29; i++) h.press("down");
  assert.match(h.screen(25), /> new.*Update 29/);
  h.press("up");
  h.screen();
  h.press("confirm");
  assert.doesNotMatch(h.screen(8), /443/);
  for (let i = 0; i < 10; i++) h.press("down");
  assert.match(h.screen(8), /443/);
  assert.ok(h.screen(8).split("\n").every((line: string) => line.length <= 8));
  h.dispose();
});
