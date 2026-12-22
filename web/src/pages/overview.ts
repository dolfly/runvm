import { el } from "../dom";
import { api, Status } from "../api";
import { t } from "../i18n";
import { fmtCount } from "../format";
import { pill, errorState, dialog } from "../ui";
import { go } from "../router";

export function renderOverview(): HTMLElement {
  const root = el("div", { class: "page" });
  const header = el("div", { class: "page-header" });
  const titleRow = el("div", { class: "row" });
  titleRow.appendChild(el("h1", { class: "page-title" }, t("page.overview.title")));
  titleRow.appendChild(el("span", { class: "spacer" }));
  const autoRef = el("button", { class: "btn ghost sm", title: t("overview.auto_refresh") });
  const liveDot = el("span", { class: "dot ok" });
  autoRef.appendChild(liveDot);
  autoRef.appendChild(document.createTextNode(t("overview.auto_refresh")));
  const refreshBtn = el("button", { class: "btn ghost sm", onclick: () => void load() }, "↻ " + t("action.refresh"));
  titleRow.appendChild(autoRef);
  titleRow.appendChild(refreshBtn);
  header.appendChild(titleRow);
  header.appendChild(el("div", { class: "page-sub" }, t("page.overview.subtitle")));
  root.appendChild(header);

  const body = el("div", { class: "overview-body" });
  root.appendChild(body);

  let broken = 0;

  async function load() {
    try {
      const st = await api.status();
      broken = 0;
      liveDot.className = "dot ok";
      draw(st);
    } catch (e) {
      broken++;
      liveDot.className = "dot danger";
      if (broken >= 3) {
        clearInterval(timer);
      }
      const msg = e instanceof Error ? e.message : String(e);
      if (body.childElementCount === 0 || broken === 1) {
        body.replaceChildren(errorState(t("error.load_failed"), msg, () => void load()));
      }
    }
  }

  function draw(st: Status) {
    body.replaceChildren();

    // KPI cards (runvm://system/monitor counters, live via the 3s poll).
    const kpi = el("div", { class: "kpi-grid" });
    kpi.appendChild(kpiCard(
      t("overview.kpi.active"),
      fmtCount(st.monitor.active_sessions),
      `android ${fmtCount(st.android.sessions)} · ios ${fmtCount(st.ios.sessions)} · h5 ${fmtCount(st.h5.sessions)}`,
    ));
    kpi.appendChild(kpiCard(t("overview.kpi.total_sessions"), fmtCount(st.monitor.total_sessions), t("overview.kpi.total_sessions_sub")));
    kpi.appendChild(kpiCard(t("overview.kpi.total_calls"), fmtCount(st.monitor.total_calls), t("overview.kpi.total_calls_sub")));
    const reclaimedCard = kpiCard(t("overview.kpi.reclaimed"), fmtCount(st.monitor.reclaimed), t("overview.kpi.reclaimed_sub"));
    if (st.monitor.reclaimed > 0) {
      reclaimedCard.appendChild(el("div", { class: "kpi-link" },
        el("button", { class: "btn link sm", onclick: () => showReclaimed(st.reclaimed) }, t("action.view_reclaimed"))));
    }
    kpi.appendChild(reclaimedCard);
    body.appendChild(kpi);

    const backendsTitle = el("div", { class: "section-title" }, t("page.overview.backends"));
    const backendGrid = el("div", { class: "card-grid" });
    backendGrid.appendChild(backendCard("android", st.android.sessions, st.android.assets_ok, st.android.assets));
    backendGrid.appendChild(backendCard("ios", st.ios.sessions, true, st.ios.scope));
    backendGrid.appendChild(backendCard("h5", st.h5.sessions, true, "—"));
    body.appendChild(backendsTitle);
    body.appendChild(backendGrid);

    const limitsTitle = el("div", { class: "section-title" }, t("page.overview.limits"));
    const limitGrid = el("div", { class: "card-grid" });
    limitGrid.appendChild(limitCard(t("meta.session_limit"), st.limits.max_sessions === 0 ? t("meta.unlimited") : fmtCount(st.limits.max_sessions)));
    limitGrid.appendChild(limitCard(t("meta.idle_timeout"), st.limits.idle_timeout));
    body.appendChild(limitsTitle);
    body.appendChild(limitGrid);

    // version footer
    body.appendChild(el("div", { class: "page-foot mono" }, `runvm ${st.version} · go${st.go} ${st.os}/${st.arch}`));
  }

  function kpiCard(label: string, value: string, sub: string): HTMLElement {
    const card = el("div", { class: "card kpi-card" });
    card.appendChild(el("div", { class: "kpi-label" }, label));
    card.appendChild(el("div", { class: "kpi-value mono" }, value));
    if (sub) card.appendChild(el("div", { class: "kpi-sub mono" }, sub));
    return card;
  }

  function backendCard(name: string, sessions: number, ok: boolean, note: string): HTMLElement {
    const card = el("div", { class: "card backend-card" });
    const top = el("div", { class: "row" });
    top.appendChild(el("span", { class: "backend-name mono" }, name));
    top.appendChild(el("span", { class: "spacer" }));
    if (ok) top.appendChild(pill("ok", t("state.available"), { dot: "ok" }));
    else top.appendChild(pill("outline", t("state.not_built"), { dot: "off" }));
    card.appendChild(top);
    card.appendChild(el("div", { class: "backend-count mono" }, fmtCount(sessions)));
    card.appendChild(el("div", { class: "backend-note", title: note }, note || "—"));
    const link = el("button", { class: "btn link sm", onclick: () => go(`/sessions?backend=${name}`) }, t("action.view_sessions") + " →");
    card.appendChild(el("div", { class: "backend-link" }, link));
    return card;
  }

  function limitCard(label: string, value: string): HTMLElement {
    const card = el("div", { class: "card" });
    card.appendChild(el("div", { class: "meta" }, label));
    card.appendChild(el("div", { class: "limit-value mono" }, value));
    return card;
  }

  function showReclaimed(list: Status["reclaimed"]) {
    const table = el("table", { class: "table" });
    table.appendChild(el("thead", {}, el("tr", {},
      el("th", {}, t("table.col.backend")), el("th", {}, t("table.col.session")),
      el("th", {}, "reason"), el("th", {}, "at"),
    )));
    const tbody = el("tbody");
    for (const r of list) {
      tbody.appendChild(el("tr", {},
        el("td", { class: "mono" }, r.backend),
        el("td", { class: "mono" }, r.session),
        el("td", { class: "mono" }, r.reason),
        el("td", { class: "mono" }, r.at),
      ));
    }
    table.appendChild(tbody);
    dialog(t("meta.reclaimed"), table, [el("button", { class: "btn ghost", onclick: () => {} }, t("action.close"))]);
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
