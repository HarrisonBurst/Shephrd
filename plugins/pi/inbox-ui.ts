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

export type Snapshot = { version: 1; working: number; running_agents?: number; items: readonly Notice[] } & (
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
  { truncateToWidth, wrapTextWithAnsi, matchesKey }: Helpers,
  mark: (intent: ReadIntent) => void,
  addToChat?: (item: Notice) => string | undefined,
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
    const unknown = items.some(item => item.open && !item.decision);
    const oldest = decisions.reduce((max, item) => Math.max(max, age(item)), 0);
    const urgent = items.some(item => item.urgent && (item.unread === true || item.open));
    const attention = `${urgent ? "URGENT · " : ""}${total(decisions.length, unknown)} awaiting you`
      + (decisions.length ? ` · oldest ${formatAge(oldest)}` : "");
    if (unlocked && previews.length) {
      return `${urgent || decisions.length || unknown ? attention + " · " : ""}✓ ${previews.map(item => plain(item.summary)).join(" · ")}`;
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

    items = [...next.items];
    redraw();
  }

  async function open() {
    if (unlocked === false || disposed || !snapshot || close) return;
    await ctx.ui.custom<void>((tui, _theme, keys, done) => {
      const collapsed = new Set(["Waiting on main", "Recent"]);
      type Row = Notice | string;
      let rows: Row[] = [];
      let selected: Row | undefined;
      let displayed: Row | undefined;
      let renderedItems: Notice[] | undefined;
      let detail: Notice | undefined;
      let offset = 0;
      let lastLine = 0;
      let warning: string | undefined;
      const canAdd = (row: Row | undefined) => addToChat && row && typeof row !== "string" && !row.read && group(row) === "Unread";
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
          const current = detail && items.find(item => same(detail, item));
          const lines: string[] = [];
          if (current) {
            lines.push(`${group(current)} · ${current.urgent ? "URGENT · " : ""}${context(current)}${formatAge(age(current))}`);
            const body = [current.summary, current.detail, ...(current.options ?? []).map(option => `Option: ${option}`),
              current.recommendation && `Recommendation: ${current.recommendation}`];
            for (const field of body) {
              if (field) lines.push(...wrapTextWithAnsi(plain(field), Math.max(1, width)));
            }
            lastLine = Math.max(0, lines.length - height);
            offset = Math.min(offset, lastLine);
          } else {
            detail = undefined;
            rows = [];
            let first: Notice | undefined;
            for (const name of ["Awaiting you", "Unread", "Waiting on main", "Recent", "Questions (routing unknown)"]) {
              const members = items.filter(item => group(item) === name);
              if (!members.length) continue;
              rows.push(name);
              const hidden = collapsed.has(name);
              lines.push(`[${hidden ? "+" : "-"}] ${name} (${members.length})`);
              if (hidden) continue;
              if (name === "Awaiting you" || name === "Unread") first ??= members[0];
              for (const item of members) {
                rows.push(item);
                const prefix = `${item.read ? "read" : item.unread === true ? "new" : "    "} ${item.urgent ? "URGENT " : ""}`;
                lines.push(`${prefix}${formatAge(age(item))} ${context(item)}${plain(item.summary)}`);
              }
            }
            const previous = selected;
            selected = rows.find(row => typeof previous === "string" ? row === previous :
              typeof row !== "string" && row.id === previous?.id) ?? first ?? rows[0];
            displayed = selected;
            renderedItems = items;
            if (!selected) {
              offset = 0;
              lines.push("Inbox empty");
            } else {
              const index = rows.indexOf(selected);
              offset = Math.max(0, index + 1 - height);
              for (let i = offset; i < lines.length; i++) lines[i] = (i === index ? "> " : "  ") + lines[i];
            }
          }
          const hint = detail ? "↑↓ scroll · Esc back" : (canAdd(selected) ? "c add to chat · " : "")
            + "↑↓ move · Enter toggle/details · r read · Esc close";
          return [...lines.slice(offset, offset + height), warning ?? hint].map(line => truncateToWidth(line, width));
        },
        handleInput(data) {
          if (close !== finish || unlocked === false) return;
          warning = undefined;
          if (keys.matches(data, "tui.select.cancel")) {
            if (!detail) return finish();
            detail = undefined;
          } else {
            const step = keys.matches(data, "tui.select.down") ? 1 : keys.matches(data, "tui.select.up") ? -1 : 0;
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
                } else if (!enter && matchesKey(data, "c") && addToChat && canAdd(selected)) {
                  warning = addToChat(selected);
                  if (!warning) {
                    mark({ id: selected.id, rev: selected.rev });
                    finish();
                    ctx.ui.notify("Inbox update added to chat. Send your follow-up when ready.");
                    return;
                  }
                } else if (enter || matchesKey(data, "r")) {
                  if (enter) {
                    detail = selected;
                    displayed = undefined;
                    offset = 0;
                  }
                  if (!selected.read) mark({ id: selected.id, rev: selected.rev });
                }
              }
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
