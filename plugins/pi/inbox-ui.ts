import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import type * as Tui from "@earendil-works/pi-tui";

export type Notice = {
  id: number;
  rev: string;
  task: string;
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

export type Snapshot = { version: 1; working: number; items: readonly Notice[] } & (
  | { active_trees: number; unknown_trees: number }
  | { active_trees?: never; unknown_trees?: never }
);
export type Preference = "completion" | "intervention" | "background" | "updates" | "summary";
type ReadIntent = Pick<Notice, "id" | "rev">;
export type Helpers = Pick<typeof Tui, "truncateToWidth" | "wrapTextWithAnsi" | "matchesKey">;

const plain = (text: string) => text.replace(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu, " ");
const same = (a: ReadIntent | undefined, b: Notice) => a?.id === b.id && a.rev === b.rev;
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

function eligible(item: Notice, preference?: Preference) {
  if (item.unread !== true || item.open) return false;
  if (preference === "completion") return item.milestone === "completion";
  if (preference && preference !== "updates") return false;
  return item.milestone === "requested" || item.milestone === "completion";
}

export function createInboxUI(
  ctx: Pick<ExtensionContext, "mode" | "ui">,
  { truncateToWidth, wrapTextWithAnsi, matchesKey }: Helpers,
  mark: (intent: ReadIntent) => void,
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

  const minute = setInterval(() => redraw(), 60000);
  minute.unref();

  function age(item: Notice) {
    return Math.max(0, Math.floor((Date.now() - Date.parse(item.created)) / 60000));
  }

  function status() {
    if (!snapshot) return "";
    const decisions = items.filter(item => group(item) === "Awaiting you");
    const waiting = items.filter(item => group(item) === "Waiting on main").length;
    const unknown = items.some(item => item.open && !item.decision);
    const oldest = decisions.reduce((max, item) => Math.max(max, age(item)), 0);
    const urgent = items.some(item => item.urgent && (item.unread === true || item.open));
    const attention = `${urgent ? "URGENT · " : ""}${total(decisions.length, unknown)} awaiting you`
      + (decisions.length ? ` · oldest ${oldest}m` : "")
      + (waiting ? ` · ${waiting} waiting on main` : "");
    if (unlocked && previews.length) {
      return `${urgent || decisions.length || waiting || unknown ? attention + " · " : ""}✓ ${previews.map(item => plain(item.summary)).join(" · ")}`;
    }
    const unread = items.filter(item => group(item) === "Unread").length;
    const count = total(unread, items.some(item => item.unread === undefined));
    const trees = snapshot.active_trees === undefined
      ? `${snapshot.working} running roots`
      : `${snapshot.active_trees} working${snapshot.unknown_trees ? ` · ${snapshot.unknown_trees} unknown` : ""}`;
    return `${attention} · ${trees} · ${count} unread · F6 inbox`;
  }

  ctx.ui.setWidget("shephrd-inbox", tui => {
    redraw = () => tui.requestRender();
    return { render: width => [truncateToWidth(status(), width)], invalidate() {} };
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

    items = ["Awaiting you", "Waiting on main", "Questions (routing unknown)", "Unread", "Recent"].flatMap(name => next.items.filter(item => group(item) === name));
    redraw();
  }

  async function open() {
    if (unlocked === false || disposed || !snapshot || close) return;
    await ctx.ui.custom<void>((tui, _theme, keys, done) => {
      let selected: Notice | undefined;
      let displayed: Notice | undefined;
      let detail = false;
      let offset = 0;
      let lastLine = 0;
      const finish = () => {
        close = undefined;
        done();
      };
      close = finish;
      return {
        invalidate() {},
        render(width) {
          if (unlocked === false || close !== finish) return [];
          const height = Math.max(1, tui.terminal.rows - 4);
          const index = items.findIndex(item => item.id === selected?.id);
          const current = items[index] ?? items[0];
          if (!current || !same(selected, current)) {
            detail = false;
            offset = 0;
          }
          selected = current;
          displayed = current;
          const lines: string[] = [];
          if (detail && current) {
            lines.push(`${group(current)} · ${current.urgent ? "URGENT · " : ""}${context(current)}${plain(current.task)} · ${age(current)}m`);
            const body = [current.summary, current.detail, ...(current.options ?? []).map(option => `Option: ${option}`),
              current.recommendation && `Recommendation: ${current.recommendation}`];
            for (const field of body) {
              if (field) lines.push(...wrapTextWithAnsi(plain(field), Math.max(1, width)));
            }
            lastLine = Math.max(0, lines.length - height);
            offset = Math.min(offset, lastLine);
          } else {
            if (!current) lines.push("Inbox empty");
            for (const [i, item] of items.entries()) {
              if (!i || group(items[i - 1]) !== group(item)) lines.push(group(item));
              const prefix = `${item === current ? ">" : " "} ${item.read ? "read" : item.unread === true ? "new" : "    "} ${item.urgent ? "URGENT " : ""}`;
              lines.push(`${prefix}${age(item)}m ${context(item)}${plain(item.task)} ${plain(item.summary)}`);
              if (item === current) offset = Math.max(0, lines.length - height);
            }
          }
          const hint = detail ? "↑↓ scroll · Esc back" : "↑↓ move · Enter details · r read · Esc close";
          return [...lines.slice(offset, offset + height), hint].map(line => truncateToWidth(line, width));
        },
        handleInput(data) {
          if (close !== finish || unlocked === false) return;
          if (keys.matches(data, "tui.select.cancel")) {
            if (!detail) return finish();
            detail = false;
          } else {
            const index = items.findIndex(item => same(selected, item));
            if (index < 0) return;
            const item = items[index];
            const step = keys.matches(data, "tui.select.down") ? 1 : keys.matches(data, "tui.select.up") ? -1 : 0;
            if (step) {
              if (detail) offset = Math.min(lastLine, Math.max(0, offset + step));
              else selected = items[index + step] ?? item;
            } else if (!detail) {
              const enter = keys.matches(data, "tui.select.confirm");
              if (!same(displayed, item) || (!enter && !matchesKey(data, "r"))) return;
              detail = enter;
              offset = 0;
              if (!item.read) mark({ id: item.id, rev: item.rev });
            }
          }
          tui.requestRender();
        },
      };
    }, { overlay: true, overlayOptions: { width: "90%" } });
  }

  function setUnlocked(value: boolean | undefined) {
    if ((disposed && value) || (unlocked === false && value === undefined)) return;
    unlocked = value;
    if (!unlocked) {
      clearPreview();
      if (unlocked === false) close?.();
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

  return { replace, reset, open, setUnlocked, dispose };
}

export function registerInboxShortcut(pi: Pick<ExtensionAPI, "registerShortcut">, current: (ctx: ExtensionContext) => ReturnType<typeof createInboxUI>) {
  pi.registerShortcut("f6", { description: "Open Shephrd inbox", handler: async ctx => {
    if (ctx.mode === "tui") await current(ctx)?.open();
  } });
}
