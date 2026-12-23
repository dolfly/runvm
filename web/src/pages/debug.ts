import { el, clear } from "../dom";
import { api, ToolInfo, blobURL, b64ToBytes } from "../api";
import { t } from "../i18n";
import { jsonTree, codeBlock, pill, errorState, emptyState, confirmDialog } from "../ui";
import { fmtMs, fmtBytes } from "../format";

const METHODS = ["initialize", "ping", "tools/list", "tools/call", "resources/list", "resources/read", "prompts/list", "prompts/get"];

interface HistoryEntry {
  method: string;
  params: unknown;
  time: string;
  ok: boolean;
  resp: unknown;
  write: boolean;
}

interface ResourceInfo {
  uri: string;
  name?: string;
  description?: string;
  mimeType?: string;
}

interface ConnectionInfo {
  serverInfo?: { name?: string; version?: string };
  protocolVersion?: string;
  capabilities?: Record<string, { listChanged?: boolean }>;
}

export function renderDebug(): HTMLElement {
  const root = el("div", { class: "debug-layout" });

  // connection bar: server identity, negotiated protocol version and the
  // actually-present capabilities are filled from the catalog's initialize
  // answer once it loads (not hard-coded).
  const conn = el("div", { class: "debug-conn" });
  const connServer = el("span", { class: "mono" });
  const connProto = el("span", { class: "mute mono" });
  const connCaps = el("span", { class: "debug-caps" });
  conn.appendChild(el("span", { class: "dot ok" }));
  conn.appendChild(el("span", {}, t("state.connected")));
  conn.appendChild(connServer);
  conn.appendChild(el("span", { class: "mute mono" }, `${t("meta.transport")}: streamable-http`));
  conn.appendChild(el("span", { class: "mute mono" }, `${t("meta.endpoint")}: /mcp`));
  conn.appendChild(connProto);
  conn.appendChild(connCaps);
  conn.appendChild(el("span", { class: "mute" }, t("debug.no_progress")));
  conn.appendChild(el("span", { class: "spacer" }));
  conn.appendChild(pill("warn", t("debug.confirm_badge")));
  root.appendChild(conn);

  const body = el("div", { class: "debug-body" });

  // Column 1: tool list (search + callable/read-only groups), with the
  // method/resource/prompt/history surface folded into a "more" panel.
  const left = el("div", { class: "debug-left" });

  const search = el("div", { class: "dbg-search" });
  const searchBox = el("div", { class: "search" });
  const searchInput = el("input", { class: "input", type: "text" });
  searchInput.placeholder = t("field.search_tools");
  searchBox.appendChild(el("span", { class: "ic" }, "⌕"));
  searchBox.appendChild(searchInput);
  search.appendChild(searchBox);
  left.appendChild(search);

  const toolList = el("div", { class: "dbg-tool-list" });
  left.appendChild(toolList);

  const more = el("div", { class: "dbg-more" });
  const moreToggle = el("button", { class: "dbg-more-toggle", "aria-expanded": "false" },
    el("span", { class: "dbg-more-arrow" }, "▸"),
    el("span", {}, t("debug.more")),
    el("span", { class: "dbg-more-items" }, t("debug.more_items")));
  const moreBody = el("div", { class: "dbg-more-body" });
  moreBody.style.display = "none";
  moreToggle.addEventListener("click", () => {
    const open = moreBody.style.display !== "none";
    moreBody.style.display = open ? "none" : "";
    moreToggle.setAttribute("aria-expanded", String(!open));
    (moreToggle.querySelector(".dbg-more-arrow") as HTMLElement).textContent = open ? "▸" : "▾";
  });
  more.appendChild(moreToggle);
  more.appendChild(moreBody);
  left.appendChild(more);

  // Column 2: tool description + input schema parameter table.
  const mid = el("div", { class: "debug-mid" });

  // Column 3: top debug window (params + send), bottom result (result/raw/lint).
  const right = el("div", { class: "debug-right" });

  const win = el("div", { class: "dbg-win" });
  const midTabs = el("div", { class: "tabs" });
  const formTab = el("button", { class: "active" }, t("debug.form"));
  const jsonTab = el("button", {}, t("debug.json"));
  midTabs.appendChild(formTab);
  midTabs.appendChild(jsonTab);
  const formWrap = el("div", { class: "dbg-params-form" });
  const jsonArea = el("textarea", { class: "textarea mono", spellcheck: "false" });
  const sendBtn = el("button", { class: "btn primary" }, t("action.send"));
  const elapsed = el("span", { class: "mute mono" }, "");
  const notCallableWarn = el("div", { class: "dbg-warn" });
  const sendBar = el("div", { class: "dbg-sendbar" });
  sendBar.appendChild(sendBtn);
  sendBar.appendChild(elapsed);
  sendBar.appendChild(el("span", { class: "spacer" }));
  sendBar.appendChild(notCallableWarn);
  sendBar.appendChild(el("button", {
    class: "btn ghost sm",
    onclick: () => { toolArgs = {}; paramsJSON = ""; renderWin(); },
  }, t("action.reset")));
  win.appendChild(el("div", { class: "dbg-mid-title mono" }, t("meta.params")));
  win.appendChild(midTabs);
  win.appendChild(formWrap);
  win.appendChild(jsonArea);
  win.appendChild(sendBar);
  right.appendChild(win);

  const result = el("div", { class: "dbg-result" });
  const rightTabs = el("div", { class: "tabs" });
  const resultTab = el("button", { class: "active" }, t("meta.result"));
  const rawTab = el("button", {}, t("meta.raw"));
  const lintTab = el("button", {}, `${t("debug.schema_check")} (0)`);
  rightTabs.appendChild(resultTab);
  rightTabs.appendChild(rawTab);
  rightTabs.appendChild(lintTab);
  const rightBody = el("div", { class: "dbg-right-body" });
  result.appendChild(rightTabs);
  result.appendChild(rightBody);
  right.appendChild(result);

  body.appendChild(left);
  body.appendChild(mid);
  body.appendChild(right);
  root.appendChild(body);

  let tools: ToolInfo[] = [];
  let resources: ResourceInfo[] = [];
  let prompts: { name: string; description: string }[] = [];
  let lint: { issues: any[]; errors: number; warnings: number } = { issues: [], errors: 0, warnings: 0 };
  let method = "tools/list";
  let tool: string | null = null;
  let history: HistoryEntry[] = [];
  let lastResp: { request: unknown; response: unknown } | null = null;
  let paramsJSON = "";
  let formMode = true;
  let rightTab: "result" | "raw" | "lint" = "result";
  let query = "";
  let toolArgs: Record<string, unknown> = {};

  async function load() {
    try {
      const [catalog, lintData] = await Promise.all([api.debugCatalog(), api.debugLint()]);
      tools = (catalog.tools || []) as ToolInfo[];
      resources = (catalog.resources || []) as ResourceInfo[];
      prompts = (catalog.prompts || []) as { name: string; description: string }[];
      lint = lintData as typeof lint;
      applyConnInfo((catalog.initialize || {}) as ConnectionInfo);
      if (!tool) {
        const qsTool = new URLSearchParams(window.location.search).get("tool");
        const target = qsTool ? tools.find((x) => x.name === qsTool) : undefined;
        // Every tool is callable now; the first one (runvm_status) is the
        // safe read-only default.
        const firstCallable = tools.find((x) => x.callable);
        const picked = target || firstCallable;
        if (picked) {
          tool = picked.name;
          method = "tools/call";
        }
      }
      renderToolList();
      renderMore();
      renderDesc();
      renderWin();
      renderRight();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      rightBody.replaceChildren(errorState(t("error.load_failed"), msg, () => void load()));
    }
  }

  function applyConnInfo(info: ConnectionInfo) {
    const name = info?.serverInfo?.name || "runvm";
    const ver = info?.serverInfo?.version;
    connServer.textContent = ver ? `${name} v${ver}` : name;
    connProto.textContent = `${t("meta.protocol")}: ${info?.protocolVersion || "—"}`;
    clear(connCaps);
    const caps = info?.capabilities;
    if (!caps) return;
    for (const [cap, spec] of Object.entries(caps)) {
      const changed = spec?.listChanged === true;
      connCaps.appendChild(el("span", {
        class: "debug-cap" + (changed ? " changed" : ""),
        title: `${cap} · listChanged: ${changed}`,
      }, cap));
    }
  }

  // --- column 1 ---

  function renderToolList() {
    clear(toolList);
    const q = query.trim().toLowerCase();
    const hits = tools.filter((tt) => tt.name.toLowerCase().includes(q) || tt.description.toLowerCase().includes(q));
    const readonlyTools = hits.filter((x) => !x.mutating);
    const writeTools = hits.filter((x) => x.mutating);
    if (!hits.length) {
      toolList.appendChild(emptyState("▦", t("empty.search.title"), t("empty.search.desc")));
      return;
    }
    if (readonlyTools.length) {
      toolList.appendChild(groupTitle(`${t("debug.readonly_group")} (${readonlyTools.length})`));
      for (const tt of readonlyTools) {
        toolList.appendChild(toolRow(tt));
      }
    }
    if (writeTools.length) {
      toolList.appendChild(groupTitle(`${t("debug.write_group")} (${writeTools.length})`));
      for (const tt of writeTools) {
        toolList.appendChild(toolRow(tt));
      }
    }
  }

  // toolRow renders one clickable row in column 1. Every tool — read-only or
  // state-changing — selects it and fills column 2 with its description and
  // schema (the old build made the read-only rows inert, so their description
  // never appeared). The group header separates read-only from write; column 2
  // repeats the distinction as a pill.
  function toolRow(tt: ToolInfo): HTMLElement {
    const row = el("div", { class: "dbg-row" + (method === "tools/call" && tool === tt.name ? " selected" : "") },
      el("span", { class: "mono" }, tt.name));
    row.addEventListener("click", () => selectTool(tt.name));
    return row;
  }

  function renderMore() {
    clear(moreBody);
    moreBody.appendChild(groupTitle(t("debug.methods")));
    for (const m of METHODS) {
      const row = el("div", { class: "dbg-row" + (method === m ? " selected" : "") }, el("span", { class: "mono" }, m));
      row.addEventListener("click", () => {
        method = m;
        if (m === "resources/read" && resources.length) paramsJSON = JSON.stringify({ uri: resources[0].uri }, null, 2);
        if (m === "prompts/get" && prompts.length) paramsJSON = JSON.stringify({ name: prompts[0].name }, null, 2);
        renderMore();
        renderWin();
      });
      moreBody.appendChild(row);
    }

    moreBody.appendChild(groupTitle(t("debug.resources")));
    for (const r of resources) {
      const row = el("div", { class: "dbg-row res" }, resRow(r.name || r.uri, r.description, r.uri));
      row.addEventListener("click", () => {
        method = "resources/read";
        paramsJSON = JSON.stringify({ uri: r.uri }, null, 2);
        renderMore();
        renderWin();
      });
      moreBody.appendChild(row);
    }

    moreBody.appendChild(groupTitle(t("debug.prompts")));
    for (const p of prompts) {
      const row = el("div", { class: "dbg-row res" }, resRow(p.name, p.description));
      row.addEventListener("click", () => {
        method = "prompts/get";
        paramsJSON = JSON.stringify({ name: p.name }, null, 2);
        renderMore();
        renderWin();
      });
      moreBody.appendChild(row);
    }

    const histTitle = el("div", { class: "dbg-group dbg-hist-head" });
    histTitle.appendChild(el("span", {}, t("debug.history")));
    histTitle.appendChild(el("span", { class: "spacer" }));
    histTitle.appendChild(el("button", { class: "btn link", onclick: () => { history = []; renderMore(); } }, t("debug.clear_history")));
    moreBody.appendChild(histTitle);
    for (const h of history) {
      const row = el("div", { class: "dbg-row hist" },
        el("span", { class: "mono" }, h.time),
        el("span", { class: "mono" }, h.method),
        h.write ? pill("warn", t("debug.write_short"), { mono: true }) : pill("outline", t("debug.read_short"), { mono: true }),
        el("span", { class: `dot ${h.ok ? "ok" : "danger"}` }));
      row.addEventListener("click", () => {
        method = h.method;
        paramsJSON = JSON.stringify(h.params, null, 2);
        lastResp = h.resp as { request: unknown; response: unknown };
        renderMore();
        renderWin();
        renderRight();
      });
      moreBody.appendChild(row);
    }
  }

  function groupTitle(text: string): HTMLElement {
    return el("div", { class: "dbg-group" }, text);
  }

  function selectTool(name: string) {
    tool = name;
    method = "tools/call";
    paramsJSON = "";
    toolArgs = {};
    formMode = true;
    renderToolList();
    renderDesc();
    renderWin();
  }

  // resRow stacks a resource/prompt's name, description and (for resources)
  // URI into one clickable row, so the left column shows more than a bare id.
  function resRow(title: string, desc?: string, uri?: string): HTMLElement {
    const col = el("div", { class: "dbg-row-main" });
    col.appendChild(el("span", { class: "mono" }, title));
    if (desc) col.appendChild(el("span", { class: "mute" }, desc));
    if (uri) col.appendChild(el("span", { class: "mono subtle" }, uri));
    return col;
  }

  searchInput.addEventListener("input", () => {
    query = searchInput.value;
    renderToolList();
  });

  // --- column 2: tool description ---

  function renderDesc() {
    clear(mid);
    mid.appendChild(el("div", { class: "dbg-mid-title mono" }, t("debug.tool_info")));
    const tt = tools.find((x) => x.name === tool);
    if (!tt) {
      mid.appendChild(emptyState("▦", t("nav.tools"), ""));
      return;
    }
    const head = el("div", { class: "dbg-desc-head" });
    head.appendChild(el("div", { class: "dbg-desc-title" },
      el("span", { class: "dbg-desc-name mono" }, tt.name),
      pill(tt.mutating ? "warn" : "ok", tt.mutating ? t("debug.write_group") : t("state.readonly"), { mono: true })));
    head.appendChild(el("div", { class: "dbg-desc-uri mono" }, "runvm://agent/tools"));
    mid.appendChild(head);

    mid.appendChild(el("div", { class: "section-title" }, t("table.col.description")));
    mid.appendChild(el("div", { class: "dbg-desc-text" }, tt.description));

    const params = paramRows(tt.inputSchema);
    mid.appendChild(el("div", { class: "section-title" }, `${t("meta.params")} (${params.length})`));
    if (params.length === 0) {
      mid.appendChild(el("div", { class: "mute" }, t("state.no_params")));
    } else {
      const table = el("table", { class: "table" });
      table.appendChild(el("thead", {}, el("tr", {},
        el("th", {}, t("table.col.field")), el("th", {}, t("table.col.type")),
        el("th", {}, t("table.col.required")), el("th", {}, t("table.col.description")),
      )));
      const tbody = el("tbody");
      for (const p of params) {
        tbody.appendChild(el("tr", {},
          el("td", { class: "mono" }, p.field),
          el("td", { class: "mono" }, p.type),
          el("td", {}, p.required ? "✓" : ""),
          el("td", {}, p.desc),
        ));
      }
      table.appendChild(tbody);
      mid.appendChild(table);
    }
  }

  // --- column 3 top: debug window (params) ---

  function renderWin() {
    clear(formWrap);
    formWrap.appendChild(el("div", { class: "dbg-field" },
      el("label", { class: "dbg-label" }, t("meta.method")),
      el("span", { class: "mono" }, method)));

    const isCall = method === "tools/call";
    // The form/JSON tabs only make sense when there is a schema form to
    // switch from; every other method uses the JSON editor as its params view.
    midTabs.style.display = isCall ? "" : "none";

    if (isCall) {
      const toolSel = el("select", { class: "select" });
      for (const tt of tools) {
        const o = el("option", { value: tt.name }, tt.name) as HTMLOptionElement;
        if (tt.name === tool) o.selected = true;
        toolSel.appendChild(o);
      }
      toolSel.addEventListener("change", () => {
        tool = toolSel.value;
        toolArgs = {};
        paramsJSON = "";
        renderToolList();
        renderDesc();
        renderWin();
      });
      formWrap.appendChild(el("div", { class: "dbg-field" },
        el("label", { class: "dbg-label" }, "tool"),
        toolSel));

      formTab.className = formMode ? "active" : "";
      jsonTab.className = formMode ? "" : "active";

      if (formMode) {
        const selectedTool = tools.find((x) => x.name === tool);
        if (selectedTool) buildSchemaForm(selectedTool.inputSchema, formWrap);
        else formWrap.appendChild(el("div", { class: "mute" }, t("state.no_params")));
        formWrap.style.display = "";
        jsonArea.style.display = "none";
      } else {
        formWrap.style.display = "none";
        jsonArea.style.display = "";
        jsonArea.value = paramsJSON;
      }
    } else {
      formWrap.style.display = "none";
      jsonArea.style.display = "";
      jsonArea.value = paramsJSON;
    }
  }

  function buildSchemaForm(schema: any, wrap: HTMLElement) {
    if (!schema || schema.type !== "object" || !schema.properties) {
      wrap.appendChild(el("div", { class: "mute" }, t("state.no_params")));
      return;
    }
    const props = schema.properties as Record<string, any>;
    const required: string[] = Array.isArray(schema.required) ? schema.required : [];
    for (const [name, spec] of Object.entries(props)) {
      const ttype = Array.isArray(spec?.type) ? spec.type[0] : spec?.type;
      let ctrl: HTMLElement;
      if (ttype === "boolean") {
        const cb = el("input", { type: "checkbox", checked: !!toolArgs[name] });
        cb.addEventListener("change", () => (toolArgs[name] = cb.checked));
        ctrl = cb;
      } else if (ttype === "number" || ttype === "integer") {
        const num = el("input", { class: "input", type: "number" });
        if (toolArgs[name] != null) num.value = String(toolArgs[name]);
        num.addEventListener("input", () => (toolArgs[name] = num.value === "" ? undefined : Number(num.value)));
        ctrl = num;
      } else {
        const txt = el("input", { class: "input", type: "text" });
        if (toolArgs[name] != null) txt.value = String(toolArgs[name]);
        txt.addEventListener("input", () => (toolArgs[name] = txt.value === "" ? undefined : txt.value));
        ctrl = txt;
      }
      const labelText = required.includes(name) ? `${name} *` : name;
      wrap.appendChild(el("div", { class: "dbg-field" },
        el("label", { class: "dbg-label" }, labelText),
        ctrl));
    }
  }

  // Sync the JSON editor (which holds {name, arguments} for tools/call) back
  // into the canonical toolArgs. Returns false when the JSON is invalid or is
  // not an object, in which case the caller keeps the previous args.
  function syncJsonToArgs(): boolean {
    try {
      const parsed = JSON.parse(jsonArea.value.trim() || "{}");
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        const args = "arguments" in parsed ? (parsed as Record<string, unknown>).arguments : parsed;
        if (args && typeof args === "object" && !Array.isArray(args)) {
          toolArgs = args as Record<string, unknown>;
          return true;
        }
      }
      return false;
    } catch {
      return false;
    }
  }

  function collectParams(): unknown {
    if (method !== "tools/call") {
      try {
        return paramsJSON.trim() ? JSON.parse(paramsJSON) : {};
      } catch {
        return paramsJSON.trim() ? paramsJSON : {};
      }
    }
    return { name: tool, arguments: { ...toolArgs } };
  }

  // isWriteCall reports whether the about-to-send call changes runvm state,
  // which the debug page gates behind a confirm dialog (and the backend behind
  // confirm=true).
  function isWriteCall(params: unknown): boolean {
    if (method !== "tools/call") return false;
    const name = (params as any)?.name;
    return !!tools.find((x) => x.name === name)?.mutating;
  }

  function writeConfirmBody(name: string, params: unknown): HTMLElement {
    const box = el("div", { class: "dbg-confirm" });
    box.appendChild(el("div", { class: "mute" }, t("debug.confirm_body")));
    box.appendChild(el("div", { class: "mono" }, name));
    box.appendChild(codeBlock(JSON.stringify(params, null, 2)));
    return box;
  }

  async function send() {
    if (sendBtn.disabled) return;
    if (method === "tools/call" && !formMode) {
      if (!syncJsonToArgs()) {
        notCallableWarn.textContent = t("error.invalid_json");
        return;
      }
    }
    const params = collectParams();
    const write = isWriteCall(params);
    if (write) {
      const name = (params as any)?.name ?? tool ?? "";
      const ok = await confirmDialog(
        t("debug.confirm_title"),
        writeConfirmBody(name, params),
        { confirmText: t("debug.confirm_btn"), danger: true },
      );
      if (!ok) return;
    }
    const started = performance.now();
    sendBtn.disabled = true;
    try {
      const resp = await api.debug({ jsonrpc: "2.0", id: 1, method, params, ...(write ? { confirm: true } : {}) });
      const ms = performance.now() - started;
      elapsed.textContent = fmtMs(ms);
      lastResp = resp as { request: unknown; response: unknown };
      const rerr = (resp.response as any)?.error;
      history.unshift({
        method,
        params,
        time: new Date().toISOString().slice(11, 19),
        ok: !rerr,
        resp: resp,
        write,
      });
      if (history.length > 20) history.pop();
      renderMore();
      renderRight();
    } catch (e) {
      elapsed.textContent = "";
      notCallableWarn.textContent = e instanceof Error ? e.message : String(e);
    } finally {
      sendBtn.disabled = false;
    }
  }

  // --- column 3 bottom: result ---

  function renderRight() {
    lintTab.textContent = `${t("debug.schema_check")} (${lint.issues.length})`;
    clear(rightBody);
    if (rightTab === "lint") {
      renderLint();
      return;
    }
    if (!lastResp) {
      rightBody.appendChild(emptyState("▤", t("debug.history"), ""));
      return;
    }
    if (rightTab === "result") {
      const response = (lastResp.response as any);
      const result = response?.result ?? response?.error;
      if (response?.error) {
        // A JSON-RPC error renders as a plain tree (code + message), never as
        // an image or a downloadable resource.
        rightBody.appendChild(jsonTree(result));
        return;
      }
      if (result == null) {
        rightBody.appendChild(emptyState("▤", t("debug.history"), ""));
        return;
      }
      for (const node of renderResultNodes(result, method, lastResp)) rightBody.appendChild(node);
    } else {
      rightBody.appendChild(codeBlock(JSON.stringify(lastResp.request, null, 2), t("meta.request"), true));
      rightBody.appendChild(codeBlock(JSON.stringify(lastResp.response, null, 2), t("meta.response"), true));
    }
  }

  function renderLint() {
    if (!lint.issues.length) {
      rightBody.appendChild(el("div", { class: "mute" }, t("debug.portability_ok")));
      return;
    }
    for (const issue of lint.issues) {
      const row = el("div", { class: "lint-row" });
      row.appendChild(pill(issue.severity === "error" ? "danger" : "warn", issue.severity === "error" ? "ERROR" : "WARN", { mono: true }));
      row.appendChild(el("span", { class: "mono" }, issue.tool));
      row.appendChild(el("span", { class: "mono mute" }, issue.rule));
      row.appendChild(el("span", { class: "mono subtle" }, issue.path));
      rightBody.appendChild(row);
    }
  }

  // --- result rendering helpers ---

  function renderResultNodes(result: any, m: string, last: { request: unknown; response: unknown }): HTMLElement[] {
    // tools/call → a callResult with a `content` array that may mix text and
    // base64 images; resources/read → `contents[0]` as text or blob.
    if (m === "tools/call" && Array.isArray(result?.content)) {
      return renderCallContent(result.content);
    }
    if (m === "resources/read" && Array.isArray(result?.contents) && result.contents.length > 0) {
      const params = (last.request as any)?.params;
      const uri = typeof params?.uri === "string" ? params.uri : "";
      return renderResourceContent(result.contents[0], uri);
    }
    return [jsonTree(result)];
  }

  function renderCallContent(content: any[]): HTMLElement[] {
    const out: HTMLElement[] = [];
    for (const item of content) {
      if (item?.type === "image") out.push(renderImage(item.data, item.mimeType));
      else if (item?.type === "text") out.push(el("pre", { class: "codeblock" }, String(item.text ?? "")));
      else out.push(jsonTree(item));
    }
    return out.length ? out : [jsonTree({ content })];
  }

  function renderResourceContent(entry: any, uri: string): HTMLElement[] {
    const mime = String(entry?.mimeType || "");
    if (entry?.blob) {
      if (mime.startsWith("image/")) return [renderImage(entry.blob, mime)];
      return [renderBinary(entry.blob, mime, uri)];
    }
    if (entry?.text != null) {
      if (mime === "application/json" || mime.endsWith("+json")) {
        let parsed: unknown;
        try {
          parsed = JSON.parse(String(entry.text));
        } catch {
          return [el("pre", { class: "codeblock" }, String(entry.text))];
        }
        return [jsonTree(parsed)];
      }
      return [el("pre", { class: "codeblock" }, String(entry.text))];
    }
    return [jsonTree(entry)];
  }

  // renderImage turns a base64 blob into an <img> and keeps a way back to the
  // raw wire bytes (the raw tab) — the debug page's "view original" affordance.
  function renderImage(data: string, mime: string): HTMLElement {
    const wrap = el("div", { class: "dbg-img" });
    const holder = el("div", { class: "img-preview" });
    holder.appendChild(el("img", { src: blobURL(data, mime || "image/png"), decoding: "async" }));
    wrap.appendChild(holder);
    const bar = el("div", { class: "dbg-img-bar" });
    bar.appendChild(el("span", { class: "mute mono" }, mime || "image/png"));
    bar.appendChild(el("span", { class: "spacer" }));
    bar.appendChild(el("button", { class: "btn ghost sm", onclick: () => { rightTab = "raw"; syncRightTabs(); renderRight(); } }, t("debug.view_raw")));
    wrap.appendChild(bar);
    return wrap;
  }

  // renderBinary shows non-image blobs (PDF, unknown) as metadata + a download
  // link instead of a JSON tree full of base64.
  function renderBinary(data: string, mime: string, uri: string): HTMLElement {
    const box = el("div", { class: "binary-info" });
    const bytes = b64ToBytes(data);
    const rows: [string, string][] = [
      [t("table.col.type"), mime || "application/octet-stream"],
      [t("table.col.size"), fmtBytes(bytes.length)],
    ];
    for (const [k, v] of rows) {
      box.appendChild(el("div", { class: "binary-row" },
        el("span", { class: "mute" }, k), el("span", { class: "mono" }, v)));
    }
    box.appendChild(el("a", { href: blobURL(data, mime || "application/octet-stream"), download: basename(uri) },
      el("button", { class: "btn ghost sm" }, t("action.download"))));
    return box;
  }

  function basename(uri: string): string {
    const seg = uri.split("?")[0].split("/").filter(Boolean).pop() || "";
    return seg || "resource";
  }

  formTab.addEventListener("click", () => {
    if (method === "tools/call" && !formMode) syncJsonToArgs();
    formMode = true;
    renderWin();
  });
  jsonTab.addEventListener("click", () => {
    if (method === "tools/call" && formMode) {
      paramsJSON = JSON.stringify({ name: tool, arguments: toolArgs }, null, 2);
    }
    formMode = false;
    renderWin();
  });
  resultTab.addEventListener("click", () => { rightTab = "result"; syncRightTabs(); renderRight(); });
  rawTab.addEventListener("click", () => { rightTab = "raw"; syncRightTabs(); renderRight(); });
  lintTab.addEventListener("click", () => { rightTab = "lint"; syncRightTabs(); renderRight(); });
  function syncRightTabs() {
    resultTab.className = rightTab === "result" ? "active" : "";
    rawTab.className = rightTab === "raw" ? "active" : "";
    lintTab.className = rightTab === "lint" ? "active" : "";
  }

  jsonArea.addEventListener("input", () => (paramsJSON = jsonArea.value));

  sendBtn.addEventListener("click", () => void send());
  const sendKey = (e: KeyboardEvent) => {
    if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
      e.preventDefault();
      if (document.body.contains(root) && !sendBtn.disabled) void send();
    }
  };
  document.addEventListener("keydown", sendKey);

  const timer = setInterval(() => {
    if (!document.body.contains(root)) {
      clearInterval(timer);
      document.removeEventListener("keydown", sendKey);
    }
  }, 1000);

  void load();
  return root;
}

function paramRows(schema: any): { field: string; type: string; required: boolean; desc: string }[] {
  if (!schema || schema.type !== "object" || !schema.properties) return [];
  const props = schema.properties as Record<string, any>;
  const required: string[] = Array.isArray(schema.required) ? schema.required : [];
  return Object.entries(props).map(([name, spec]) => ({
    field: name,
    type: schemaType(spec),
    required: required.includes(name),
    desc: spec?.description || "",
  }));
}

function schemaType(spec: any): string {
  if (!spec) return "";
  const t = spec.type;
  if (Array.isArray(t)) return t.join(" | ");
  return t || "";
}
