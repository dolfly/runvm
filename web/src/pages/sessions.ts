import { el } from "../dom";
import { api, Status } from "../api";
import { t } from "../i18n";
import { fmtTimeShort } from "../format";
import { pill, errorState } from "../ui";

type StatusSeg = "active" | "all" | "reclaimed";
type Backend = "all" | "android" | "ios" | "h5";

interface Row {
  kind: "live" | "reclaimed";
  backend: string;
  session: string;
  target: string;
  lastUsed: string;
  status: string;
  statusVariant: "ok" | "warn" | "outline";
  statusMono: boolean;
}

// readBackend pulls the initial backend filter from the query string, so the
// overview's "查看会话 →" links can land on a pre-filtered sessions page.
function readBackend(): Backend {
  const b = new URLSearchParams(window.location.search).get("backend");
  if (b === "android" || b === "ios" || b === "h5") return b;
  return "all";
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
  const refreshBtn = el("button", { class: "btn ghost sm", onclick: () => void load() }, "↻ " + t("action.refresh"));
  titleRow.appendChild(autoRef);
  titleRow.appendChild(refreshBtn);
  header.appendChild(titleRow);
  header.appendChild(el("div", { class: "page-sub" }, t("page.sessions.subtitle")));
  root.appendChild(header);

  let statusSeg: StatusSeg = "all";
  let backend: Backend = readBackend();
  let query = "";
  let last: Status | null = null;
  let broken = 0;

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
    listHost.replaceChildren(renderTable(shown));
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
      el("th", {}, t("table.col.backend")),
      el("th", {}, t("table.col.session")),
      el("th", {}, t("table.col.target")),
      el("th", {}, t("table.col.last_used")),
      el("th", {}, t("table.col.state")),
    ));
    const tbody = el("tbody");
    for (const r of rows) {
      const status = pill(r.statusVariant, r.status, { mono: r.statusMono });
      tbody.appendChild(el("tr", {},
        el("td", { class: "mono" }, r.backend),
        el("td", { class: "mono" }, r.session),
        el("td", { class: "mono", title: r.target }, r.target || "—"),
        el("td", { class: "mono" }, r.lastUsed ? fmtTimeShort(r.lastUsed) : "—"),
        el("td", {}, status),
      ));
    }
    table.appendChild(thead);
    table.appendChild(tbody);
    return table;
  }

  function buildRows(st: Status): Row[] {
    const rows: Row[] = [];
    for (const a of st.sessions.android) {
      rows.push({
        kind: "live", backend: "android", session: a.session, target: "—",
        lastUsed: a.last_used, status: t("sessions.state.active"), statusVariant: "ok", statusMono: false,
      });
    }
    for (const id of st.sessions.ios) {
      rows.push({
        kind: "live", backend: "ios", session: id, target: "—",
        lastUsed: "", status: t("sessions.state.active"), statusVariant: "ok", statusMono: false,
      });
    }
    for (const h of st.sessions.h5) {
      const dead = h.state === "dead";
      rows.push({
        kind: "live", backend: "h5", session: h.session, target: h.target,
        lastUsed: h.last_used,
        status: dead ? t("sessions.state.dead") : t("sessions.state.active"),
        statusVariant: dead ? "warn" : "ok", statusMono: false,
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
