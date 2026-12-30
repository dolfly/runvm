import { el } from "../dom";
import { api, Status } from "../api";
import { t } from "../i18n";
import { fmtTimeShort } from "../format";
import { pill, errorState, toast, confirmDialog } from "../ui";

type StatusSeg = "active" | "all" | "reclaimed";
type Backend = "all" | "android" | "ios" | "h5";

interface Engines {
  in_use: number;
  idle: number;
  created: number;
}

interface Row {
  kind: "live" | "reclaimed";
  backend: string;
  session: string;
  target: string;
  lastUsed: string;
  status: string;
  statusVariant: "ok" | "warn" | "outline";
  statusMono: boolean;
  // Live-only detail fields (target/profile/state/last_used/engines, DO-727).
  state?: string;
  profile?: string;
  ephemeral?: boolean;
  engine?: string;
  pool?: number;
  engines?: Engines;
}

// readBackend pulls the initial backend filter from the query string, so the
// overview's "查看会话 →" links can land on a pre-filtered sessions page.
function readBackend(): Backend {
  const b = new URLSearchParams(window.location.search).get("backend");
  if (b === "android" || b === "ios" || b === "h5") return b;
  return "all";
}

// rowKey identifies a row uniquely for selection/expansion bookkeeping. The
// separator cannot appear in a backend or session id, so it is unambiguous.
function rowKey(r: Row): string {
  return `${r.backend}\u0000${r.session}`;
}

export function renderSessions(): HTMLElement {
  const root = el("div", { class: "page" });
  const header = el("div", { class: "page-header" });
  const titleRow = el("div", { class: "row" });
  titleRow.appendChild(el("h1", { class: "page-title" }, t("page.sessions.title")));
  titleRow.appendChild(el("span", { class: "spacer" }));
  const autoRef = el("button", { class: "btn ghost sm", title: t("overview.auto_refresh") });
  const liveDot = el("span", { class: "dot ok" });
  autoRef.appendChild(liveDot);
  autoRef.appendChild(document.createTextNode(t("overview.auto_refresh")));
  const closeSelectedBtn = el("button", {
    class: "btn danger sm",
    onclick: () => void closeSelected(),
  }, t("sessions.close_selected"));
  const refreshBtn = el("button", { class: "btn ghost sm", onclick: () => void load() }, "↻ " + t("action.refresh"));
  titleRow.appendChild(autoRef);
  titleRow.appendChild(closeSelectedBtn);
  titleRow.appendChild(refreshBtn);
  header.appendChild(titleRow);
  header.appendChild(el("div", { class: "page-sub" }, t("page.sessions.subtitle")));
  root.appendChild(header);

  let statusSeg: StatusSeg = "all";
  let backend: Backend = readBackend();
  let query = "";
  let last: Status | null = null;
  let broken = 0;
  const selected = new Set<string>();
  const expanded = new Set<string>();

  // Filter bar: search + backend + status segment.
  const filterBar = el("div", { class: "sessions-filter" });
  const search = el("input", { class: "input mono", placeholder: t("field.search_session"), value: "" });
  search.addEventListener("input", () => {
    query = search.value.toLowerCase();
    draw();
  });
  filterBar.appendChild(search);

  const backendSel = el("select", { class: "select sm" });
  for (const [v, label] of [
    ["all", t("overview.filter_all")],
    ["android", "android"],
    ["ios", "ios"],
    ["h5", "h5"],
  ] as [Backend, string][]) {
    const o = el("option", { value: v }, label) as HTMLOptionElement;
    if (v === backend) o.selected = true;
    backendSel.appendChild(o);
  }
  backendSel.addEventListener("change", () => {
    backend = backendSel.value as Backend;
    draw();
  });
  filterBar.appendChild(backendSel);

  const seg = el("div", { class: "segmented" });
  const segButtons: [StatusSeg, HTMLButtonElement][] = [];
  for (const [v, label] of [
    ["active", t("sessions.seg.active")],
    ["all", t("sessions.seg.all")],
    ["reclaimed", t("sessions.seg.reclaimed")],
  ] as [StatusSeg, string][]) {
    const b = el("button", {}, label);
    b.addEventListener("click", () => {
      statusSeg = v;
      syncSeg();
      draw();
    });
    segButtons.push([v, b]);
    seg.appendChild(b);
  }
  // The active class must follow every click, not just the mount-time default:
  // draw() re-renders only the table, so the segment needs its own sync.
  function syncSeg() {
    for (const [v, b] of segButtons) {
      b.className = statusSeg === v ? "active" : "";
    }
  }
  syncSeg();
  filterBar.appendChild(seg);
  root.appendChild(filterBar);

  const listHost = el("div", { class: "sessions-body" });
  root.appendChild(listHost);

  function syncBatch() {
    const n = selected.size;
    closeSelectedBtn.disabled = n === 0;
    closeSelectedBtn.textContent = n > 0 ? `${t("sessions.close_selected")} (${n})` : t("sessions.close_selected");
  }
  syncBatch();

  async function load() {
    try {
      last = await api.status();
      broken = 0;
      liveDot.className = "dot ok";
      draw();
    } catch (e) {
      broken++;
      liveDot.className = "dot danger";
      if (broken >= 3) clearInterval(timer);
      const msg = e instanceof Error ? e.message : String(e);
      if (listHost.childElementCount === 0 || broken === 1) {
        listHost.replaceChildren(errorState(t("error.load_failed"), msg, () => void load()));
      }
    }
  }

  function draw() {
    if (!last) return;
    const rows = buildRows(last);
    const shown = rows.filter(matches);
    // Prune the selection to live rows that still exist: a reaper, another
    // console, or the MCP transport may have closed a selected session since
    // we selected it, and a stale key would only inflate the batch count.
    const liveKeys = new Set(rows.filter((r) => r.kind === "live").map(rowKey));
    for (const k of [...selected]) {
      if (!liveKeys.has(k)) selected.delete(k);
    }
    listHost.replaceChildren(renderTable(shown));
    syncBatch();
  }

  function matches(r: Row): boolean {
    if (statusSeg === "active" && r.kind !== "live") return false;
    if (statusSeg === "reclaimed" && r.kind !== "reclaimed") return false;
    if (backend !== "all" && r.backend !== backend) return false;
    if (query && !(r.session.toLowerCase().includes(query) || r.target.toLowerCase().includes(query))) return false;
    return true;
  }

  function renderTable(rows: Row[]): HTMLElement {
    if (rows.length === 0) {
      return el("div", { class: "state" }, el("div", { class: "title" }, t("empty.sessions.title")));
    }

    const table = el("table", { class: "table" });
    const thead = el("thead", {}, el("tr", {},
      el("th", { class: "check-col" }),
      el("th", {}, t("table.col.backend")),
      el("th", {}, t("table.col.session")),
      el("th", {}, t("table.col.target")),
      el("th", {}, t("table.col.last_used")),
      el("th", {}, t("table.col.state")),
      el("th", { class: "action-col" }, t("table.col.action")),
    ));
    const tbody = el("tbody");
    for (const r of rows) {
      tbody.appendChild(renderRow(r));
      if (expanded.has(rowKey(r))) tbody.appendChild(renderDetailRow(r));
    }
    table.appendChild(thead);
    table.appendChild(tbody);
    return table;
  }

  function renderRow(r: Row): HTMLElement {
    const key = rowKey(r);
    const isLive = r.kind === "live";

    const cb = el("input", { type: "checkbox", checked: selected.has(key) }) as HTMLInputElement;
    cb.disabled = !isLive;
    cb.addEventListener("click", (e) => e.stopPropagation());
    cb.addEventListener("change", () => {
      if (cb.checked) selected.add(key);
      else selected.delete(key);
      syncBatch();
      // re-render just this row's selected class without rebuilding the table
      tr.className = rowClass();
    });

    const status = pill(r.statusVariant, r.status, { mono: r.statusMono });

    const closeCell = isLive
      ? el("button", { class: "btn danger sm", onclick: (e: Event) => { e.stopPropagation(); void closeOne(r); } }, t("sessions.close"))
      : el("span", { class: "mute" }, t("sessions.detail.no_close"));

    const actionCell = el("td", { class: "action-col" });
    if (isLive && r.backend === "h5") {
      actionCell.appendChild(el("button", {
        class: "btn sm",
        onclick: (e: Event) => { e.stopPropagation(); void openLive(r); },
      }, t("sessions.live")));
    }
    actionCell.appendChild(closeCell);

    const chevron = el("span", { class: "chev" }, expanded.has(key) ? "▾" : "▸");

    function rowClass(): string {
      let c = "";
      if (!isLive) c = "reclaimed";
      if (selected.has(key)) c += " selected";
      return c;
    }

    const tr = el("tr", { class: rowClass() });
    tr.appendChild(el("td", { class: "check-col" }, cb));
    tr.appendChild(el("td", { class: "mono" }, r.backend));
    tr.appendChild(el("td", { class: "mono", style: "cursor:pointer" }, chevron, r.session));
    tr.appendChild(el("td", { class: "mono", title: r.target }, r.target || "—"));
    tr.appendChild(el("td", { class: "mono" }, r.lastUsed ? fmtTimeShort(r.lastUsed) : "—"));
    tr.appendChild(el("td", {}, status));
    tr.appendChild(actionCell);

    // Clicking anywhere on the row (except the checkbox and close button, which
    // stop propagation) toggles the detail panel.
    tr.addEventListener("click", () => toggleExpanded(key));
    return tr;
  }

  function renderDetailRow(r: Row): HTMLElement {
    const td = el("td", { colspan: 7 });
    td.appendChild(renderDetail(r));
    return el("tr", { class: "detail-row" }, td);
  }

  function renderDetail(r: Row): HTMLElement {
    const dl = el("dl", { class: "sessions-detail" });
    const fields: [string, string][] = [];
    if (r.kind === "live") {
      fields.push([t("table.col.backend"), r.backend]);
      fields.push([t("table.col.session"), r.session]);
      fields.push([t("table.col.target"), r.target || "—"]);
      fields.push([t("table.col.state"), r.state ?? t("sessions.state.active")]);
      fields.push([t("table.col.last_used"), r.lastUsed ? fmtTimeShort(r.lastUsed) : "—"]);
      if (r.engine) fields.push([t("sessions.detail.engine"), r.engine]);
      if (r.pool !== undefined) fields.push([t("table.col.pool"), String(r.pool)]);
      if (r.engines) {
        fields.push([t("table.col.engines"), t("sessions.detail.engines_count", {
          in_use: r.engines.in_use,
          idle: r.engines.idle,
          created: r.engines.created,
        })]);
      }
      if (r.profile !== undefined) fields.push([t("sessions.detail.profile"), r.profile || "—"]);
      if (r.ephemeral !== undefined) fields.push([t("sessions.detail.ephemeral"), r.ephemeral ? t("sessions.detail.ephemeral_yes") : t("sessions.detail.ephemeral_no")]);
    } else {
      fields.push([t("table.col.backend"), r.backend]);
      fields.push([t("table.col.session"), r.session]);
      fields.push([t("meta.reclaimed"), r.status]);
      fields.push([t("table.col.last_used"), r.lastUsed ? fmtTimeShort(r.lastUsed) : "—"]);
    }
    for (const [k, v] of fields) {
      dl.appendChild(el("div", { class: "row" }, el("dt", {}, k), el("dd", {}, v)));
    }
    return dl;
  }

  function toggleExpanded(key: string) {
    if (expanded.has(key)) expanded.delete(key);
    else expanded.add(key);
    draw();
  }

  async function closeOne(r: Row) {
    const ok = await confirmDialog(
      t("sessions.close_confirm_title"),
      t("sessions.close_confirm_body", { n: 1, list: r.session }),
      { confirmText: t("sessions.close"), danger: true },
    );
    if (!ok) return;
    await doClose([{ backend: r.backend, session: r.session }]);
  }

  // openLive mints a one-time live-view link for an h5 session and opens the
  // viewer page in a new tab. The link is single-use and viewer-bound, so it is
  // never stored anywhere.
  async function openLive(r: Row) {
    try {
      const res = await api.liveCreate(r.session);
      window.open(res.url, "_blank", "noopener");
      toast("ok", t("sessions.live_created", { url: res.url }));
    } catch (e) {
      toast("danger", t("sessions.live_failed"), e instanceof Error ? e.message : String(e));
    }
  }

  async function closeSelected() {
    if (!last) return;
    const items: { backend: string; session: string }[] = [];
    for (const r of buildRows(last)) {
      if (r.kind === "live" && selected.has(rowKey(r))) {
        items.push({ backend: r.backend, session: r.session });
      }
    }
    if (items.length === 0) return;
    const list = items.map((i) => i.session).join(", ");
    const ok = await confirmDialog(
      t("sessions.close_confirm_title"),
      t("sessions.close_confirm_body", { n: items.length, list }),
      { confirmText: t("sessions.close"), danger: true },
    );
    if (!ok) return;
    await doClose(items);
  }

  async function doClose(items: { backend: string; session: string }[]) {
    try {
      const res = await api.closeSessions(items);
      const failed = (res.results || []).filter((r) => r.error);
      if (failed.length === 0) {
        toast("ok", t("sessions.close_ok", { n: res.closed }));
      } else {
        toast("warn", t("sessions.close_failed"), failed.map((f) => `${f.session}: ${f.error}`).join("\n"));
      }
      // Drop the successfully closed sessions from the selection.
      for (const r of res.results || []) {
        if (!r.error) selected.delete(`${r.backend}\u0000${r.session}`);
      }
      await load();
    } catch (e) {
      toast("danger", t("sessions.close_failed"), e instanceof Error ? e.message : String(e));
    }
  }

  function buildRows(st: Status): Row[] {
    const rows: Row[] = [];
    for (const a of st.sessions.android) {
      rows.push({
        kind: "live", backend: "android", session: a.session, target: a.target || "—",
        lastUsed: a.last_used, status: t("sessions.state.active"), statusVariant: "ok", statusMono: false,
        engine: a.engine, pool: a.pool, engines: a.engines,
      });
    }
    for (const i of st.sessions.ios) {
      rows.push({
        kind: "live", backend: "ios", session: i.session, target: i.target || "—",
        lastUsed: i.last_used, status: t("sessions.state.active"), statusVariant: "ok", statusMono: false,
        engine: i.engine, pool: i.pool, engines: i.engines,
      });
    }
    for (const h of st.sessions.h5) {
      const dead = h.state === "dead";
      rows.push({
        kind: "live", backend: "h5", session: h.session, target: h.target,
        lastUsed: h.last_used,
        status: dead ? t("sessions.state.dead") : t("sessions.state.active"),
        statusVariant: dead ? "warn" : "ok", statusMono: false,
        state: dead ? "dead" : "alive", profile: h.profile, ephemeral: h.ephemeral,
      });
    }
    for (const r of st.reclaimed) {
      rows.push({
        kind: "reclaimed", backend: r.backend, session: r.session, target: "—",
        lastUsed: r.at, status: r.reason, statusVariant: "outline", statusMono: true,
      });
    }
    return rows;
  }

  const timer = setInterval(() => {
    if (!document.body.contains(root)) {
      clearInterval(timer);
      return;
    }
    void load();
  }, 3000);

  void load();
  return root;
}
