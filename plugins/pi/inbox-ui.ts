import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import type * as Tui from "@earendil-works/pi-tui";

export type Notice = {
  id: number;
  rev: string;
  task: string;
  title?: string;
  review?: string;
  kind: "decision" | "result" | "update" | "blocker";
  summary: string;
  read: boolean;
  unread?: boolean;
  question?: number;
  decision?: "waiting_main" | "awaiting_you" | "answered";
  closed?: boolean;
  detail?: string;
  open: boolean;
  pending: boolean;
  created: string;
  event: string;
  options?: readonly string[];
  recommendation?: string;
  urgent?: boolean;
  request?: number;
  milestone?: "requested" | "completion";
};

export type Snapshot = { main?: boolean; version: 1; working: number; running_agents?: number; items: readonly Notice[] } & (
  | { active_trees: number; unknown_trees: number }
  | { active_trees?: never; unknown_trees?: never }
);
export type Preference = "completion" | "intervention" | "background" | "updates" | "summary";
type ReadIntent = Pick<Notice, "id" | "rev">;
export type Helpers = Pick<typeof Tui, "visibleWidth" | "truncateToWidth" | "wrapTextWithAnsi" | "matchesKey">;

const plain = (text: string) => text.replace(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu, " ");
const same = (a: ReadIntent | undefined, b: Notice) => a?.id === b.id && a.rev === b.rev;

function displayText(item: Notice, text: string) {
  if (item.kind !== "result" || item.event !== "task.result" || item.open || item.urgent ||
      item.question !== undefined || item.decision || item.options?.length || item.recommendation) return text;
  return text.replace(
    /^(\s*(?:merged|PR opened for review(?: \(not merged\))?)),? +so +(?:g_\d+ can be (?:revoked|closed)|we can (?:close|revoke) g_\d+)(?=[:.;](?:\s|$)|[ \t]*(?:[\r\n]|$))/i,
    "$1",
  );
}

function title(item: Notice) {
  const summary = displayText(item, item.summary);
  if (summary !== item.summary) {
    const pull = summary.match(/^([^:\r\n]+): +https:\/\/github\.com\/[\w-]+\/([\w.-]+)\/pull\/(\d+)\b/);
    if (pull) return plain(pull[1]).trim() + " · " + pull[2] + " #" + pull[3];
  }
  for (const line of summary.split(/\r\n?|\n/)) {
    const lead = plain(line).trim().replace(/^(?:#{1,6}|[-*>])\s+/, "")
      .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1").replace(/\*\*|\x60/g, "").trim();
    if (lead) return lead.split(/(?<=[.!?。！？])\s+|;\s+/, 1)[0];
  }
  return item.kind;
}

function total(n: number, incomplete: boolean) {
  if (!incomplete) return String(n);
  return n ? n + "+" : "?";
}

function group(item: Notice) {
  if (!item.open) return item.unread === true ? "Unread" : "Recent";
  if (item.decision === "awaiting_you") return "Awaiting you";
  if (item.decision === "waiting_main") return "Waiting on main";
  return "Questions (routing unknown)";
}

const context = (item: Notice) => (item.closed ? "closed · " : "") + (item.decision === "answered" ? "answered · " : "");

function formatAge(minutes: number) {
  if (!minutes) return "now";
  if (minutes < 60) return `${minutes}min`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h` + (minutes % 60 ? ` ${minutes % 60}min` : "");
  const days = Math.floor(hours / 24);
  if (days < 7) return `${days}d` + (hours % 24 ? ` ${hours % 24}h` : "");
  return `${Math.floor(days / 7)}w` + (days % 7 ? ` ${days % 7}d` : "");
}

function eligible(item: Notice, preference?: Preference) {
  if (item.unread !== true || item.open) return false;
  if (preference === "completion") return item.milestone === "completion";
  if (preference && preference !== "updates") return false;
  return item.milestone === "requested" || item.milestone === "completion";
}

export function createInboxUI(
  ctx: Pick<ExtensionContext, "mode" | "ui">,
  { visibleWidth, truncateToWidth, wrapTextWithAnsi, matchesKey }: Helpers,
  mark: (intent: ReadIntent) => Promise<boolean>,
  addToChat?: (item: Notice) => string | undefined,
  persistent?: { enabled(): boolean; toggle(): void },
) {
  if (ctx.mode !== "tui") return;
  let snapshot: Snapshot | undefined;
  let items: Notice[] = [];
  let unlocked: boolean | undefined;
  let disposed = false;
  let redraw = () => {};
  let close: (() => void) | undefined;
  let previews: Notice[] = [];
  let timer: ReturnType<typeof setTimeout> | undefined;

  type ReadState = { rev: string; state: "sending" | "waiting" | "failed" };
  const reads = new Map<number, ReadState>();

  async function requestRead(item: Notice) {
    const prior = reads.get(item.id);
    if (item.read || (prior && prior.state !== "failed")) return;
    const pending: ReadState = { rev: item.rev, state: "sending" };
    reads.set(item.id, pending);
    redraw();
    const accepted = await mark({ id: item.id, rev: item.rev }).catch(() => false);
    if (reads.get(item.id) !== pending) return;
    pending.state = accepted ? "waiting" : "failed";
    redraw();
  }

  const minute = setInterval(() => redraw(), 60000);
  minute.unref();

  function age(item: Notice) {
    return Math.max(0, Math.floor((Date.now() - Date.parse(item.created)) / 60000));
  }

  function status() {
    if (!snapshot) return "";
    const decisions = items.filter(item => group(item) === "Awaiting you");
    const unknown = items.some(item => item.open && !item.decision);
    const oldest = decisions.reduce((max, item) => Math.max(max, age(item)), 0);
    const urgent = items.some(item => item.urgent && (item.unread === true || item.open));
    const attention = `${urgent ? "URGENT · " : ""}${total(decisions.length, unknown)} awaiting you`
      + (decisions.length ? ` · oldest ${formatAge(oldest)}` : "");
    if (unlocked && previews.length) {
      return `${urgent || decisions.length || unknown ? attention + " · " : ""}✓ ${previews.map(item => truncateToWidth(title(item), 60)).join(" · ")}`;
    }
    const unread = items.filter(item => group(item) === "Unread").length;
    const count = total(unread, items.some(item => item.unread === undefined));
    const running = snapshot.running_agents ?? snapshot.active_trees;
    const activity = running === undefined
      ? `${snapshot.working} running roots`
      : `${running} working`;
    return `${attention} · ${activity} · ${count} unread · F6 inbox`;
  }

  ctx.ui.setWidget("shephrd-inbox", tui => {
    redraw = () => tui.requestRender();
    return { render: width => [truncateToWidth((persistent ? `Persistent ${persistent.enabled() ? "on" : "off"} · ` : "") + status(), width)], invalidate() {} };
  });

  function clearPreview() {
    clearTimeout(timer);
    previews = [];
  }

  function replace(next: Snapshot, baseline = false, preferences: ReadonlyMap<number, Preference> = new Map()) {
    if (disposed) return;
    if (!snapshot || baseline || !unlocked) clearPreview();
    else {
      const previous = new Map(snapshot.items.map(item => [item.id, item.rev]));
      const candidates = next.items.filter(item => eligible(item, item.request === undefined ? undefined : preferences.get(item.request)));
      const fresh = candidates.filter(item => previous.get(item.id) !== item.rev);
      if (fresh.length) {
        clearPreview();
        previews = fresh;
        timer = setTimeout(() => {
          clearPreview();
          redraw();
        }, 5000);
      } else {
        const active = new Map(previews.map(item => [item.id, item.rev]));
        previews = candidates.filter(item => active.get(item.id) === item.rev);
      }
    }
    snapshot = next;

    items = [...next.items];
    for (const [id, pending] of reads) {
      if (baseline || !items.some(item => item.id === id && item.rev === pending.rev && !item.read)) reads.delete(id);
    }
    redraw();
  }

  async function open() {
    if (unlocked === false || disposed || !snapshot || close) return;
    await ctx.ui.custom<void>((tui, theme, keys, done) => {
      const collapsed = new Set(["Waiting on main", "Recent"]);
      type Row = Notice | string;
      let rows: Row[] = [];
      let selected: Row | undefined;
      let displayed: Row | undefined;
      let renderedItems: Notice[] | undefined;
      let detail: Notice | undefined;
      let top = 0;
      let offset = 0;
      let lastLine = 0;
      let warning: string | undefined;
      const canAdd = (row: Row | undefined) => addToChat && row && typeof row !== "string" && (
        (group(row) === "Awaiting you" && row.question !== undefined) ||
        (!detail && !row.read && group(row) === "Unread")
      );
      const finish = () => {
        close = undefined;
        done();
      };
      close = finish;
      return {
        invalidate() {},
        render(width) {
          if (unlocked === false || close !== finish) return [];
          const framed = width >= 12 && tui.terminal.rows >= 10;
          const height = Math.max(1, Math.min(30, tui.terminal.rows - (framed ? 10 : 4)));
          const cells = Math.max(1, width - (framed ? 4 : 0));
          const current = detail && items.find(item => same(detail, item));
          const lines: string[] = [];
          const label = (name: string) => name === "Unread" ? "Unread updates" : name;
          const meta = (item: Notice) => (item.urgent ? "URGENT · " : "") +
            (item.kind === "blocker" ? "Blocker · " : "") + context(item);
          let heading = "Shephrd inbox" + (persistent ? ` · p persistent ${persistent.enabled() ? "on" : "off"}` : "");
          if (current) {
            heading = label(group(current)) + " · " + meta(current) + formatAge(age(current));
            let lead = true;
            function append(field?: string, label?: string) {
              if (!field && !label) return;
              if (lines.length) lines.push("");
              let prefix = label ? theme.bold(label) + " " : "";
              for (const raw of (field ?? "").split(/\r\n?|\n/)) {
                const line = prefix + plain(raw);
                prefix = "";
                if (!line) lines.push("");
                else for (const part of wrapTextWithAnsi(line, cells)) {
                  if (lead && !label && part.trim()) {
                    lines.push(theme.bold(part));
                    lead = false;
                  } else lines.push(part);
                }
              }
            }
            append(displayText(current, current.summary));
            if (current.detail) append(displayText(current, current.detail));
            for (const option of current.options ?? []) append(option, "Option:");
            if (current.recommendation) append(current.recommendation, "Recommendation:");
            lastLine = Math.max(0, lines.length - height);
            offset = Math.min(offset, lastLine);
          } else {
            detail = undefined;
            const previous = selected;
            const index = previous ? rows.indexOf(previous) : -1;
            const oldRows = rows;
            rows = [];
            let first: Notice | undefined;
            for (const name of ["Awaiting you", "Unread", "Waiting on main", "Recent", "Questions (routing unknown)"]) {
              const members = items.filter(item => group(item) === name);
              if (!members.length) continue;
              rows.push(name);
              const hidden = collapsed.has(name);
              const category = name === "Awaiting you" || name === "Waiting on main" ? " · Decisions" : "";
              lines.push(`[${hidden ? "+" : "-"}] ${label(name)} (${members.length})${category}`);
              if (hidden) continue;
              if (name === "Awaiting you" || name === "Unread") first ??= members[0];
              for (const item of members) {
                rows.push(item);
                const state = item.read ? "read" : item.unread === true ? "new" : "";
                const elapsed = cells >= 32 ? formatAge(age(item)).padEnd(10) + " " : "";
                lines.push(state.padEnd(4) + "  " + elapsed + meta(item) + truncateToWidth(title(item), 60));
              }
            }
            const find = (target?: Row) => rows.find(row => typeof target === "string" ? row === target :
              typeof row !== "string" && row.id === target?.id);
            selected = find(previous);
            if (previous && typeof previous !== "string" && group(previous) === "Unread" &&
                (!selected || typeof selected === "string" || group(selected) !== "Unread")) {
              for (const neighbor of [oldRows[index + 1], oldRows[index - 1]]) {
                const next = find(neighbor);
                if (next && typeof next !== "string" && group(next) === "Unread") {
                  selected = next;
                  break;
                }
              }
            }
            selected ??= first ?? rows[0];
            if (!selected) {
              top = 0;
              lines.push("Inbox empty");
            } else {
              const position = rows.indexOf(selected);
              if (index >= 0 && index >= top && index < top + height) top += position - index;
              top = Math.max(0, Math.min(lines.length - height, position, Math.max(top, position + 1 - height)));
              for (let i = top; i < Math.min(lines.length, top + height); i++) {
                const line = (i === position ? "> " : "  ") + lines[i];
                lines[i] = i === position ? theme.bold(theme.fg("accent", line)) :
                  typeof rows[i] === "string" ? theme.bold(line) : line;
              }
            }
          }
          const start = current ? offset : top;
          const body = lines.slice(start, start + height);
          while (body.length < height) body.push("");
          const target = current ?? selected;
          displayed = target;
          renderedItems = items;
          const feedback = target && typeof target !== "string" && reads.get(target.id);
          const chat = canAdd(target) ? "c add to chat · " : "";
          const hint = current ? "↑↓ j/k scroll · Esc back" : (cells >= 74 || (!chat && cells >= 56) ? "↑↓ j/k move · Enter toggle/details · r read · Esc close" : "↑↓ j/k · Enter open · r read · Esc close");
          const message = !feedback ? undefined : feedback.state === "failed"
            ? "Read not confirmed · " + (current ? "Esc then " : "") + "r to retry"
            : "Marking read…" + (feedback.state === "waiting" ? " awaiting snapshot" : "");
          const footer = [chat + (warning ?? message ?? hint)];
          if (persistent) {
            const toggle = "p to toggle persistence";
            const combined = footer[0] + " · " + toggle;
            if (visibleWidth(combined) <= cells) footer[0] = combined;
            else footer.push(toggle);
          }
          if (!framed) return [...body, ...footer].map(line => truncateToWidth(line, cells));
          const frame = (line: string) => {
            const clipped = truncateToWidth(line, cells);
            return "│ " + clipped + " ".repeat(Math.max(0, cells - visibleWidth(clipped))) + " │";
          };
          if (lines.length > height) heading += `   ${start + 1}-${start + height}/${lines.length}`;
          const rule = "─".repeat(width - 2);
          return ["╭" + rule + "╮", frame(theme.bold(heading)), "├" + rule + "┤", ...body.map(frame),
            "├" + rule + "┤", ...footer.map(frame), "╰" + rule + "╯"];
        },
        handleInput(data) {
          if (close !== finish || unlocked === false) return;
          warning = undefined;
          if (keys.matches(data, "tui.select.cancel")) {
            if (!detail) return finish();
            detail = undefined;
            displayed = undefined;
          } else if (persistent && matchesKey(data, "p")) {
            persistent.toggle();
            redraw();
          } else if (matchesKey(data, "c") && addToChat && displayed && typeof displayed !== "string" &&
                     renderedItems === items && canAdd(displayed)) {
            warning = addToChat(displayed);
            if (!warning) {
              void requestRead(displayed);
              finish();
              const kind = displayed.open ? "question" : "update";
              ctx.ui.notify(`Inbox ${kind} added to chat. Send your follow-up when ready.`);
              return;
            }
          } else {
            const step = keys.matches(data, "tui.select.down") || matchesKey(data, "j") ? 1 :
              keys.matches(data, "tui.select.up") || matchesKey(data, "k") ? -1 : 0;
            if (detail) {
              if (step) offset = Math.min(lastLine, Math.max(0, offset + step));
            } else if (selected && renderedItems === items) {
              if (step) {
                selected = rows[rows.indexOf(selected) + step] ?? selected;
                displayed = undefined;
              } else if (selected === displayed) {
                const enter = keys.matches(data, "tui.select.confirm");
                if (typeof selected === "string") {
                  if (!enter) return;
                  if (!collapsed.delete(selected)) collapsed.add(selected);
                  renderedItems = undefined;
                } else if (enter || matchesKey(data, "r")) {
                  if (enter) {
                    detail = selected;
                    displayed = undefined;
                    offset = 0;
                  }
                  void requestRead(selected);
                }
              }
            }
          }
          tui.requestRender();
        },
      };
    }, { overlay: true, overlayOptions: () => ({ width: Math.min(100, Math.max(1, (process.stdout.columns ?? 80) - 6)) }) });
  }

  function setUnlocked(value: boolean | undefined) {
    if ((disposed && value) || (unlocked === false && value === undefined)) return;
    unlocked = value;
    if (!unlocked) {
      clearPreview();
      if (unlocked === false) {
        reads.clear();
        close?.();
      }
      redraw();
    }
  }

  function reset() {
    snapshot = undefined;
    items = [];
    setUnlocked(false);
  }

  function dispose() {
    if (disposed) return;
    disposed = true;
    clearInterval(minute);
    setUnlocked(false);
    ctx.ui.setWidget("shephrd-inbox", undefined);
  }

  return { redraw: () => redraw(), replace, reset, open, setUnlocked, dispose };
}

export function registerInboxShortcut(pi: Pick<ExtensionAPI, "registerShortcut">, current: (ctx: ExtensionContext) => ReturnType<typeof createInboxUI>) {
  pi.registerShortcut("f6", { description: "Open Shephrd inbox", handler: async ctx => {
    if (ctx.mode === "tui") await current(ctx)?.open();
  } });
}
