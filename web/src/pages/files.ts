import { el, clear, append } from "../dom";
import { api, ResourceEntry, NamespaceEntry, ArchiveEntry, blobURL } from "../api";
import { t, tn } from "../i18n";
import { fmtBytes, fmtTimeShort, shaPrefix } from "../format";
import { go } from "../router";
import { jsonTree, emptyState, errorState, pill, toast, confirmDialog, dialog } from "../ui";
import { renderMarkdown } from "../markdown";

type Kind = "image" | "json" | "md" | "text" | "doc" | "sheet" | "slides" | "pdf" | "other";

interface Tree {
  name: string;
  full: string; // namespace-qualified path, e.g. "user/docs"
  dir: boolean;
  uri?: string; // file URI for leaf nodes
  children: Tree[];
}

const USER_ROOT = "user";
const RES_ROOT = "resources";

const ARCHIVE_EXTS = [".zip", ".tar.gz", ".tgz", ".gz"];

function isArchiveEntry(entry: ResourceEntry): boolean {
  const n = (entry.name || "").toLowerCase();
  return ARCHIVE_EXTS.some((e) => n.endsWith(e));
}

function classify(name: string, mime: string): Kind {
  const ext = name.slice(name.lastIndexOf(".") + 1).toLowerCase();
  const IMG = ["png", "jpg", "jpeg", "gif", "webp", "bmp", "svg"];
  const TEXT = ["txt", "log", "yaml", "yml", "toml", "csv", "ini", "conf", "go", "js", "css", "html", "sh"];
  if (mime.startsWith("image/") || IMG.includes(ext)) return "image";
  if (mime === "application/json" || ext === "json") return "json";
  if (ext === "md" || ext === "markdown") return "md";
  if (mime.startsWith("text/") || TEXT.includes(ext)) return "text";
  if (ext === "docx") return "doc";
  if (ext === "xlsx") return "sheet";
  if (ext === "pptx") return "slides";
  if (ext === "pdf") return "pdf";
  return "other";
}

function extOfName(name: string): string {
  const i = name.lastIndexOf(".");
  return i >= 0 ? name.slice(i + 1).toLowerCase() : "file";
}

export function renderFiles(): HTMLElement {
  const root = el("div", { class: "files-layout" });

  // three panes
  const treePane = el("div", { class: "files-tree-pane" });
  const listPane = el("div", { class: "files-list-pane" });
  const viewPane = el("div", { class: "files-view-pane" });
  root.appendChild(treePane);
  root.appendChild(listPane);
  root.appendChild(viewPane);

  // tree pane header + body
  treePane.appendChild(el("div", { class: "editor-bar" }, el("span", { class: "mute" }, "runvm://")));
  const treeEl = el("div", { class: "file-tree" });
  treePane.appendChild(treeEl);

  // View and search state. View survives navigation (it lives in the URL
  // query); search is transient.
  let view: "list" | "icons" = new URLSearchParams(window.location.search).get("view") === "icons" ? "icons" : "list";
  let query = "";

  // list pane toolbar: navigation, search, view toggle, new folder, upload
  const listBar = el("div", { class: "editor-bar" });
  const upBtn = el("button", { class: "btn icon sm", title: ".." }, "↑");
  const crumb = el("div", { class: "files-crumb mono" });
  const searchInput = el("input", { type: "text", class: "input mono", placeholder: t("files.search_placeholder"), value: query }) as HTMLInputElement;
  const searchBox = el("div", { class: "search sm" },
    el("span", { class: "ic" }, "⌕"),
    searchInput,
  );
  const viewSeg = el("div", { class: "segmented", title: t("files.view_title") });
  const viewListBtn = el("button", { class: view === "list" ? "active" : "" }, t("files.view_list"));
  const viewIconsBtn = el("button", { class: view === "icons" ? "active" : "" }, t("files.view_icons"));
  viewSeg.appendChild(viewListBtn);
  viewSeg.appendChild(viewIconsBtn);
  const newFolderBtn = el("button", { class: "btn ghost sm" }, t("files.new_folder"));
  const uploadBtn = el("button", { class: "btn primary sm" }, "↑ " + t("action.upload"));
  const fileInput = el("input", { type: "file", multiple: "true", style: "display:none" });
  listBar.appendChild(upBtn);
  listBar.appendChild(crumb);
  listBar.appendChild(el("span", { class: "spacer" }));
  listBar.appendChild(searchBox);
  listBar.appendChild(viewSeg);
  listBar.appendChild(newFolderBtn);
  listBar.appendChild(uploadBtn);
  listBar.appendChild(fileInput);
  listPane.appendChild(listBar);
  const listBody = el("div", { class: "files-list-body" });
  listPane.appendChild(listBody);

  // view pane
  const viewBar = el("div", { class: "editor-bar" });
  viewPane.appendChild(viewBar);
  const viewBody = el("div", { class: "files-view-body" });
  viewPane.appendChild(viewBody);
  const statusBar = el("div", { class: "statusbar mono" });
  viewPane.appendChild(statusBar);

  let files: ResourceEntry[] = [];
  let groups: NamespaceEntry[] = [];
  let cwd = new URLSearchParams(window.location.search).get("path") || USER_ROOT;
  let selected: string | null = new URLSearchParams(window.location.search).get("file"); // file URI
  let selectedSystem: string | null = null;
  let editing = false;
  let dirty = false;
  let editContent = "";
  let editKind: Kind = "text";
  let statePill: HTMLElement | null = null;
  let archiveName: string | null = null;
  let archiveSelected: string | null = null;
  let docParas: string[] = [];
  let docGrid: string[][] = [];

  // --- data / navigation ---

  function filesUnder(rootName: string): ResourceEntry[] {
    return files.filter((f) => f.uri.startsWith(`runvm://${rootName}/`));
  }

  function currentRoot(): string {
    return cwd === RES_ROOT || cwd.startsWith(RES_ROOT + "/") ? RES_ROOT : USER_ROOT;
  }

  // relPath is the cwd relative to its root ("" at the root itself).
  function relPath(): string {
    if (cwd === "" || cwd === USER_ROOT || cwd === RES_ROOT) return "";
    const i = cwd.indexOf("/");
    return i >= 0 ? cwd.slice(i + 1) : "";
  }

  function scopedFiles(): ResourceEntry[] {
    return filesUnder(currentRoot());
  }

  function buildTree(rootName: string): Tree[] {
    const roots: Tree[] = [];
    const ensure = (nodes: Tree[], seg: string, full: string, dir: boolean, uri?: string): Tree => {
      let n = nodes.find((x) => x.name === seg && x.dir === dir);
      if (!n) {
        n = { name: seg, full, dir, uri, children: [] };
        nodes.push(n);
      }
      return n;
    };
    for (const f of filesUnder(rootName)) {
      const name = f.name || "";
      const segs = name.split("/").filter(Boolean);
      let cur = roots;
      let acc = "";
      segs.forEach((seg, i) => {
        acc = acc ? `${acc}/${seg}` : seg;
        const full = `${rootName}/${acc}`;
        const isLast = i === segs.length - 1;
        const isDir = f.dir === true || !isLast;
        if (isDir) cur = ensure(cur, seg, full, true).children;
        else ensure(cur, seg, full, false, f.uri);
      });
    }
    const sortNodes = (nodes: Tree[]) => {
      nodes.sort((a, b) => (a.dir === b.dir ? a.name.localeCompare(b.name) : a.dir ? -1 : 1));
      for (const n of nodes) if (n.dir) sortNodes(n.children);
    };
    sortNodes(roots);
    return roots;
  }

  function renderTree() {
    treeEl.replaceChildren();
    for (const g of groups) {
      treeEl.appendChild(el("div", { class: "tree-group" }, `${g.name}/`));
      if (g.kind === "readonly") {
        for (const child of g.children || []) {
          const node = el("div", { class: "tree-node readonly" + (selectedSystem === child.uri ? " selected" : "") });
          node.appendChild(el("span", { class: "tree-ic" }, "▦"));
          node.appendChild(el("span", { class: "tree-name mono" }, child.name));
          node.appendChild(pill("outline", t("state.readonly")));
          node.addEventListener("click", () => viewSystem(child.uri));
          treeEl.appendChild(node);
        }
      } else {
        for (const n of buildTree(g.name)) treeEl.appendChild(renderTreeNode(n, 0));
      }
    }
  }

  function viewSystem(uri: string) {
    selectedSystem = uri;
    selected = null;
    editing = false;
    dirty = false;
    archiveName = null;
    archiveSelected = null;
    renderTree();
    renderList();
    void renderView();
  }

  function renderTreeNode(n: Tree, depth: number): HTMLElement {
    const holder = el("div");
    const isSelected = !n.dir && n.uri && selected === n.uri;
    const node = el("div", { class: "tree-node" + (isSelected ? " selected" : "") });
    node.style.paddingLeft = `${depth * 12 + 8}px`;
    const arrow = el("span", { class: "tree-arrow" }, n.dir ? "▾" : "");
    node.appendChild(arrow);
    node.appendChild(el("span", { class: "tree-name mono" }, n.name));
    node.addEventListener("click", () => {
      if (n.dir) setCwd(n.full);
      else if (n.uri) select(n.uri);
    });
    holder.appendChild(node);
    if (n.dir) {
      let open = true;
      const childWrap = el("div");
      for (const c of n.children) childWrap.appendChild(renderTreeNode(c, depth + 1));
      arrow.addEventListener("click", (e) => {
        e.stopPropagation();
        open = !open;
        arrow.textContent = open ? "▾" : "▸";
        childWrap.style.display = open ? "" : "none";
      });
      holder.appendChild(childWrap);
    }
    return holder;
  }

  function setCwd(dir: string) {
    cwd = dir;
    selectedSystem = null;
    selected = null;
    archiveName = null;
    archiveSelected = null;
    // Keep the view (and any other query params) so icon/list survives
    // navigation; only path and file are rewritten.
    const params = new URLSearchParams(window.location.search);
    params.set("path", dir);
    params.delete("file");
    go(`/resources/files?${params.toString()}`);
    renderTree();
    renderList();
    renderCrumb();
    renderView();
  }

  function select(uri: string) {
    selected = uri;
    selectedSystem = null;
    editing = false;
    dirty = false;
    archiveName = null;
    archiveSelected = null;
    const params = new URLSearchParams(window.location.search);
    params.set("path", cwd);
    params.set("file", uri);
    go(`/resources/files?${params.toString()}`);
    renderTree();
    renderList();
    void renderView();
  }

  function setView(v: "list" | "icons") {
    if (v === view) return;
    view = v;
    const params = new URLSearchParams(window.location.search);
    params.set("view", v);
    go(`/resources/files?${params.toString()}`);
  }

  function renderCrumb() {
    clear(crumb);
    const segs = cwd ? cwd.split("/").filter(Boolean) : [];
    const rootLink = el("span", { class: "crumb-seg" }, "runvm://");
    rootLink.addEventListener("click", () => setCwd(""));
    crumb.appendChild(rootLink);
    let acc = "";
    for (const s of segs) {
      acc = acc ? `${acc}/${s}` : s;
      crumb.appendChild(el("span", { class: "crumb-slash" }, "/"));
      const seg = el("span", { class: "crumb-seg mono" }, s);
      const target = acc;
      seg.addEventListener("click", () => setCwd(target));
      crumb.appendChild(seg);
    }
  }

  function directChildren(): { dirs: string[]; files: ResourceEntry[] } {
    const dirs = new Set<string>();
    const direct: ResourceEntry[] = [];
    const rel = relPath();
    const prefix = rel ? rel + "/" : "";
    for (const f of scopedFiles()) {
      const name = f.name || "";
      const rest = rel ? (name.startsWith(prefix) ? name.slice(prefix.length) : null) : name;
      if (rest === null || rest === "") continue;
      const i = rest.indexOf("/");
      if (i >= 0) {
        dirs.add(rest.slice(0, i));
        continue;
      }
      // An explicit directory entry (Mkdir) is a direct child directory, not
      // a file.
      if (f.dir === true) {
        dirs.add(rest);
        continue;
      }
      direct.push(f);
    }
    return { dirs: [...dirs].sort(), files: direct };
  }

  function renderList() {
    listBody.replaceChildren();
    const inUser = currentRoot() === USER_ROOT;
    uploadBtn.style.display = inUser ? "" : "none";
    newFolderBtn.style.display = inUser ? "" : "none";

    if (cwd === "") {
      listBody.appendChild(emptyState("▤", t("nav.resources"), t("files.pick_namespace")));
      return;
    }
    const { dirs, files: direct } = directChildren();
    const q = query.trim().toLowerCase();
    const dirsFiltered = q ? dirs.filter((d) => d.toLowerCase().includes(q)) : dirs;
    const filesFiltered = q ? direct.filter((f) => (f.name || "").toLowerCase().includes(q)) : direct;
    const total = dirsFiltered.length + filesFiltered.length;

    if (!total) {
      if (q) {
        listBody.appendChild(emptyState("⌕", t("empty.search.title"), t("empty.search.desc")));
      } else if (inUser) {
        listBody.appendChild(emptyState("▤", t("empty.files.title"), t("empty.files.desc"),
          el("button", { class: "btn ghost sm", onclick: () => fileInput.click() }, t("empty.upload_action"))));
      } else {
        listBody.appendChild(emptyState("▤", t("empty.files.title"), t("empty.files.desc")));
      }
      return;
    }

    if (view === "icons") {
      renderIconList(dirsFiltered, filesFiltered);
    } else {
      renderTableList(dirsFiltered, filesFiltered);
    }
    listBody.appendChild(el("div", { class: "files-count mono" }, tn("unit.items", total)));
  }

  function renderTableList(dirs: string[], files: ResourceEntry[]) {
    const table = el("table", { class: "table" });
    table.appendChild(el("thead", {}, el("tr", {},
      el("th", {}, t("table.col.name")), el("th", { class: "num" }, t("table.col.size")), el("th", {}, t("table.col.modified")),
    )));
    const tbody = el("tbody");
    for (const d of dirs) {
      const row = el("tr", {});
      row.appendChild(el("td", { class: "mono" }, "▸ " + d + "/"));
      row.appendChild(el("td", { class: "num" }, "—"));
      row.appendChild(el("td", {}, "—"));
      row.style.cursor = "pointer";
      row.addEventListener("click", () => setCwd(`${cwd}/${d}`));
      tbody.appendChild(row);
    }
    for (const f of files) {
      const row = el("tr", { class: selected === f.uri ? "selected" : "" });
      row.appendChild(el("td", { class: "mono" }, (f.name || "").split("/").pop() || f.name || ""));
      row.appendChild(el("td", { class: "num" }, fmtBytes(f.size || 0)));
      row.appendChild(el("td", { class: "mono", title: f.mod_time || "" }, f.mod_time ? fmtTimeShort(f.mod_time) : "—"));
      row.style.cursor = "pointer";
      row.addEventListener("click", () => select(f.uri));
      tbody.appendChild(row);
    }
    table.appendChild(tbody);
    listBody.appendChild(table);
  }

  function renderIconList(dirs: string[], files: ResourceEntry[]) {
    const grid = el("div", { class: "files-icons" });
    for (const d of dirs) {
      const cell = el("div", { class: "file-icon" });
      cell.appendChild(el("div", { class: "file-icon-glyph" }, "▸"));
      cell.appendChild(el("div", { class: "file-icon-name mono" }, d));
      cell.title = d + "/";
      cell.addEventListener("click", () => setCwd(`${cwd}/${d}`));
      grid.appendChild(cell);
    }
    for (const f of files) {
      const cell = el("div", { class: "file-icon" });
      cell.appendChild(el("div", { class: "file-icon-glyph" }, glyphFor(f)));
      cell.appendChild(el("div", { class: "file-icon-name mono" }, (f.name || "").split("/").pop() || f.name || ""));
      cell.title = f.name || "";
      cell.addEventListener("click", () => select(f.uri));
      grid.appendChild(cell);
    }
    listBody.appendChild(grid);
  }

  function glyphFor(entry: ResourceEntry): string {
    switch (kindOf(entry)) {
      case "image": return "▣";
      case "json": return "{ }";
      case "md": return "¶";
      case "text": return "≡";
      case "doc": return "W";
      case "sheet": return "#";
      case "slides": return "▦";
      case "pdf": return "≣";
      default: return "▤";
    }
  }

  // --- view / edit ---

  function kindOf(entry: ResourceEntry): Kind {
    return classify(entry.name || "", entry.mimeType || "");
  }

  async function renderView() {
    clear(viewBar);
    clear(viewBody);
    clear(statusBar);
    if (selectedSystem) {
      await renderSystemView();
      return;
    }
    if (!selected) {
      viewBody.appendChild(emptyState("▤", t("empty.files.title"), t("empty.files.desc")));
      return;
    }
    const entry = files.find((f) => f.uri === selected);
    if (!entry) {
      viewBody.appendChild(errorState(t("error.not_found"), selected));
      return;
    }
    const writable = entry.writable === true;
    let kind = kindOf(entry);
    // The document preview/edit endpoints only serve the user store; office
    // documents under the read-only resources/ namespace fall back to download.
    if (!writable && (kind === "doc" || kind === "sheet" || kind === "slides")) {
      kind = "other";
    }
    editKind = kind;

    if (isArchiveEntry(entry)) {
      await renderArchive(entry);
      return;
    }

    // header bar
    viewBar.appendChild(el("span", { class: "mono" }, entry.name || ""));
    viewBar.appendChild(pill("neutral", extLabel(entry), { mono: true }));
    statePill = pill(writable ? "ok" : "outline", writable ? t("state.writable") : t("state.readonly"), { dot: writable ? "ok" : undefined });
    viewBar.appendChild(statePill);
    viewBar.appendChild(el("span", { class: "spacer" }));

    if (!writable) {
      viewBar.appendChild(el("span", { class: "mute" }, t("files.readonly_desc")));
    } else if (!editing && isEditableKind(kind)) {
      viewBar.appendChild(el("button", { class: "btn ghost sm", onclick: () => void enterEdit() }, t("action.edit")));
    }
    if (!editing && isDownloadableKind(kind)) {
      viewBar.appendChild(el("button", { class: "btn ghost sm", onclick: () => download(entry) }, t("action.download")));
    }

    if (editing) {
      viewBar.appendChild(el("button", { class: "btn primary sm", onclick: () => void save() }, t("action.save")));
      viewBar.appendChild(el("button", { class: "btn ghost sm", onclick: () => void discard() }, t("action.discard")));
    }

    try {
      if (kind === "doc" || kind === "sheet" || kind === "slides") {
        if (editing) {
          renderDocEditor(kind);
        } else {
          await renderDocPreview(entry);
        }
      } else {
        const r = await api.read(entry.uri);
        if (kind === "image") {
          if (r.blob) {
            const url = blobURL(r.blob, r.mimeType || "image/png");
            const holder = el("div", { class: "img-preview" });
            holder.appendChild(el("img", { src: url, decoding: "async" }));
            viewBody.appendChild(holder);
          }
        } else if (kind === "pdf") {
          if (r.blob) {
            const frame = el("iframe", { class: "pdf-frame", src: blobURL(r.blob, "application/pdf"), title: entry.name || "" });
            viewBody.appendChild(frame);
          }
        } else if (kind === "other") {
          if (r.blob) {
            viewBody.appendChild(binaryInfo(entry));
          }
        } else {
          const text = r.text ?? "";
          if (editing) {
            renderEditor(text);
          } else if (kind === "json") {
            let parsed: unknown;
            try {
              parsed = JSON.parse(text);
              viewBody.appendChild(jsonTree(parsed));
            } catch {
              viewBody.appendChild(errorState(t("error.invalid_json"), ""));
            }
          } else if (kind === "md") {
            const prose = el("div", { class: "prose" });
            prose.innerHTML = renderMarkdown(text);
            viewBody.appendChild(prose);
          } else {
            const pre = el("pre", { class: "codeblock" }, text);
            viewBody.appendChild(pre);
          }
        }
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      viewBody.appendChild(errorState(t("error.load_failed"), msg));
    }

    clear(statusBar);
    append(statusBar,
      el("span", {}, extLabel(entry)),
      el("span", {}, fmtBytes(entry.size || 0)),
      entry.mod_time ? el("span", { title: entry.mod_time }, entry.mod_time) : null,
      entry.sha256 ? el("span", {}, `sha256 ${shaPrefix(entry.sha256)}…`) : null,
      el("span", { class: "spacer" }),
      writable ? pill("ok", t("state.writable"), { dot: "ok" }) : pill("outline", t("state.readonly")),
    );
  }

  async function renderSystemView() {
    let ns: { uri: string; description?: string } | null = null;
    for (const g of groups) {
      const child = (g.children || []).find((c) => c.uri === selectedSystem);
      if (child) {
        ns = child;
        break;
      }
    }
    if (!ns) {
      viewBody.appendChild(errorState(t("error.not_found"), selectedSystem || ""));
      return;
    }
    viewBar.appendChild(el("span", { class: "mono" }, ns.uri));
    viewBar.appendChild(pill("outline", t("state.readonly")));
    viewBar.appendChild(el("span", { class: "spacer" }));
    if (ns.description) viewBar.appendChild(el("span", { class: "mute" }, ns.description));

    try {
      const r = await api.read(ns.uri);
      const text = r.text ?? "";
      try {
        viewBody.appendChild(jsonTree(JSON.parse(text)));
      } catch {
        viewBody.appendChild(el("pre", { class: "codeblock" }, text));
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      viewBody.appendChild(errorState(t("error.load_failed"), msg));
    }

    clear(statusBar);
    append(statusBar,
      el("span", {}, "application/json"),
      el("span", { class: "spacer" }),
      pill("outline", t("state.readonly")),
    );
  }

  async function renderArchive(entry: ResourceEntry) {
    const writable = entry.writable === true;
    archiveName = entry.name || "";

    viewBar.appendChild(el("span", { class: "mono" }, entry.name || ""));
    viewBar.appendChild(pill("neutral", extLabel(entry), { mono: true }));
    statePill = pill(writable ? "ok" : "outline", writable ? t("state.writable") : t("state.readonly"), { dot: writable ? "ok" : undefined });
    viewBar.appendChild(statePill);
    viewBar.appendChild(el("span", { class: "spacer" }));
    if (writable && currentRoot() === USER_ROOT) {
      viewBar.appendChild(el("button", { class: "btn primary sm", onclick: () => void extractArchive(entry) }, t("files.extract")));
    }

    let entries: ArchiveEntry[] = [];
    try {
      const r = await api.archiveList(entry.name || "");
      entries = r.entries || [];
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      viewBody.appendChild(errorState(t("error.load_failed"), msg));
      return;
    }
    if (!archiveSelected || !entries.some((x) => x.name === archiveSelected)) {
      archiveSelected = (entries.find((x) => !x.dir) || entries[0])?.name ?? null;
    }

    const split = el("div", { class: "archive-split" });
    const left = el("div", { class: "archive-list" });
    const right = el("div", { class: "archive-view" });
    split.appendChild(left);
    split.appendChild(right);

    left.appendChild(el("div", { class: "editor-bar" }, el("span", { class: "mute" }, tn("unit.items", entries.length))));
    const lbody = el("div", { class: "archive-list-body" });
    const table = el("table", { class: "table" });
    table.appendChild(el("thead", {}, el("tr", {},
      el("th", {}, t("table.col.name")), el("th", { class: "num" }, t("table.col.size")), el("th", {}, t("table.col.type")),
    )));
    const tbody = el("tbody");
    const rows: { tr: HTMLElement; name: string }[] = [];
    for (const e of entries) {
      const row = el("tr", { class: archiveSelected === e.name ? "selected" : "" });
      row.appendChild(el("td", { class: "mono" }, (e.dir ? "▸ " : "") + e.name));
      row.appendChild(el("td", { class: "num" }, e.dir ? "—" : fmtBytes(e.size)));
      row.appendChild(el("td", {}, e.dir ? t("files.dir_type") : extOfName(e.name)));
      row.style.cursor = "pointer";
      row.addEventListener("click", () => {
        archiveSelected = e.name;
        for (const r of rows) r.tr.className = r.name === archiveSelected ? "selected" : "";
        void renderArchiveEntry(right, e);
      });
      rows.push({ tr: row, name: e.name });
      tbody.appendChild(row);
    }
    table.appendChild(tbody);
    lbody.appendChild(table);
    left.appendChild(lbody);

    viewBody.appendChild(split);
    await renderArchiveEntry(right, entries.find((x) => x.name === archiveSelected) ?? null);
  }

  async function renderArchiveEntry(right: HTMLElement, e: ArchiveEntry | null) {
    clear(right);
    if (!e) {
      right.appendChild(emptyState("▤", t("empty.files.title"), t("files.pick_entry")));
      return;
    }
    if (e.dir) {
      right.appendChild(emptyState("▸", e.name + "/", t("files.dir_type")));
      return;
    }
    try {
      const r = await api.archiveRead(archiveName || "", e.name);
      const kind = classify(e.name, r.mimeType || "");
      if (kind === "image") {
        if (r.blob) {
          const holder = el("div", { class: "img-preview" });
          holder.appendChild(el("img", { src: blobURL(r.blob, r.mimeType || "image/png"), decoding: "async" }));
          right.appendChild(holder);
        }
      } else if (kind === "json") {
        try {
          right.appendChild(jsonTree(JSON.parse(r.text ?? "")));
        } catch {
          right.appendChild(el("pre", { class: "codeblock" }, r.text ?? ""));
        }
      } else if (kind === "md") {
        const prose = el("div", { class: "prose" });
        prose.innerHTML = renderMarkdown(r.text ?? "");
        right.appendChild(prose);
      } else if (r.text != null) {
        right.appendChild(el("pre", { class: "codeblock" }, r.text));
      } else {
        right.appendChild(binaryInfoBox(e.name, r.mimeType || "", r.size || 0));
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      right.appendChild(errorState(t("error.load_failed"), msg));
    }
  }

  function binaryInfoBox(name: string, mime: string, size: number): HTMLElement {
    const box = el("div", { class: "binary-info" });
    const rows: [string, string][] = [
      [t("table.col.name"), name],
      [t("table.col.type"), mime || "—"],
      [t("table.col.size"), fmtBytes(size)],
    ];
    for (const [k, v] of rows) {
      box.appendChild(el("div", { class: "binary-row" },
        el("span", { class: "mute" }, k), el("span", { class: "mono" }, v)));
    }
    return box;
  }

  async function extractArchive(entry: ResourceEntry) {
    try {
      const r = await api.archiveExtract(entry.name || "", relPath());
      toast("ok", t("state.saved"), t("files.extracted_n", { n: r.extracted }));
      archiveName = null;
      archiveSelected = null;
      await reload();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      toast("danger", t("error.save_failed"), msg);
    }
  }

  function newFolder() {
    if (currentRoot() !== USER_ROOT) {
      toast("danger", t("files.drag_disabled"));
      return;
    }
    const input = el("input", { class: "input mono", placeholder: t("files.new_folder_placeholder"), style: "width:100%;" }) as HTMLInputElement;
    const result = new Promise<string | null>((resolve) => {
      let done = false;
      const d = dialog(t("files.new_folder_title"), input, [
        el("button", { class: "btn ghost", onclick: () => finish(null) }, t("action.cancel")),
        el("button", { class: "btn primary", onclick: () => finish(input.value.trim()) }, t("action.create")),
      ]);
      function finish(v: string | null) {
        if (done) return;
        done = true;
        d.close();
        resolve(v);
      }
      input.focus();
      input.addEventListener("keydown", (e) => {
        if (e.key === "Enter") finish(input.value.trim());
      });
    });
    void result.then(async (name) => {
      if (!name) return;
      const rel = relPath();
      const target = rel ? `${rel}/${name}` : name;
      try {
        await api.mkdir(target);
        toast("ok", t("state.saved"), `runvm://user/${target}`);
        await reload();
      } catch (e) {
        const msg = e instanceof Error ? e.message : String(e);
        toast("danger", t("error.save_failed"), msg);
      }
    });
  }

  function extLabel(entry: ResourceEntry): string {
    return extOfName(entry.name || "");
  }

  function binaryInfo(entry: ResourceEntry): HTMLElement {
    const box = el("div", { class: "binary-info" });
    const rows: [string, string][] = [
      [t("table.col.size"), fmtBytes(entry.size || 0)],
      [t("table.col.type"), entry.mimeType || "—"],
      [t("meta.modified"), entry.mod_time || "—"],
      [t("meta.sha256"), entry.sha256 || "—"],
    ];
    for (const [k, v] of rows) {
      box.appendChild(el("div", { class: "binary-row" },
        el("span", { class: "mute" }, k), el("span", { class: "mono" }, v)));
    }
    return box;
  }

  function isEditableKind(kind: Kind): boolean {
    return kind === "json" || kind === "md" || kind === "text" || kind === "doc" || kind === "sheet";
  }

  function isDownloadableKind(kind: Kind): boolean {
    return kind === "image" || kind === "other" || kind === "slides" || kind === "pdf";
  }

  async function enterEdit() {
    const entry = files.find((f) => f.uri === selected);
    if (!entry) return;
    const kind = kindOf(entry);
    if (kind === "doc" || kind === "sheet") {
      try {
        const payload = await api.documentRead(entry.name || "");
        docParas = payload.paragraphs || [];
        docGrid = payload.grid || [];
        editing = true;
        dirty = false;
        await renderView();
      } catch (e) {
        const msg = e instanceof Error ? e.message : String(e);
        toast("danger", t("error.load_failed"), msg);
      }
      return;
    }
    editing = true;
    dirty = false;
    void renderView();
  }

  function markDirty() {
    if (dirty) return;
    dirty = true;
    if (statePill) {
      statePill.className = "pill warn";
      statePill.textContent = t("state.dirty");
    }
  }

  function renderEditor(text: string) {
    editContent = text;
    const ta = el("textarea", { class: "textarea mono files-editor", spellcheck: "false" });
    ta.value = text;
    ta.addEventListener("input", () => {
      editContent = ta.value;
      markDirty();
    });
    viewBody.appendChild(ta);
  }

  // renderDocPreview converts a docx/xlsx/pptx to HTML on the server and shows
  // it. The server HTML-escapes every piece of document text, so innerHTML is
  // safe here.
  async function renderDocPreview(entry: ResourceEntry) {
    const r = await api.documentPreview(entry.name || "");
    const box = el("div", { class: "doc-preview" });
    box.innerHTML = r.html || "";
    if (!(r.html || "").trim()) {
      viewBody.appendChild(emptyState("▤", t("empty.files.title"), t("files.doc_empty")));
      return;
    }
    viewBody.appendChild(box);
  }

  // renderDocEditor renders the lightweight editor for a docx (paragraph
  // textarea) or xlsx (cell grid).
  function renderDocEditor(kind: Kind) {
    if (kind === "sheet") {
      const wrap = el("div", { class: "sheet-editor" });
      const table = el("table", { class: "table sheet-grid" });
      for (let r = 0; r < docGrid.length; r++) {
        const tr = el("tr");
        for (let c = 0; c < docGrid[r].length; c++) {
          const input = el("input", { class: "input mono sheet-cell", value: docGrid[r][c] }) as HTMLInputElement;
          input.addEventListener("input", () => {
            docGrid[r][c] = input.value;
            markDirty();
          });
          tr.appendChild(el("td", {}, input));
        }
        table.appendChild(tr);
      }
      wrap.appendChild(table);
      viewBody.appendChild(wrap);
      return;
    }
    // docx: one paragraph per line.
    const ta = el("textarea", { class: "textarea mono files-editor", spellcheck: "false" });
    ta.value = docParas.join("\n");
    ta.addEventListener("input", () => {
      docParas = ta.value.split("\n");
      markDirty();
    });
    viewBody.appendChild(ta);
  }

  async function save() {
    const entry = files.find((f) => f.uri === selected);
    if (!entry) return;
    if (editKind === "doc") {
      try {
        await api.documentSave(entry.name || "", { paragraphs: docParas });
        editing = false;
        dirty = false;
        toast("ok", t("state.saved"));
        await reload();
      } catch (e) {
        const msg = e instanceof Error ? e.message : String(e);
        viewBody.prepend(errorState(t("error.save_failed"), msg));
      }
      return;
    }
    if (editKind === "sheet") {
      try {
        await api.documentSave(entry.name || "", { grid: docGrid });
        editing = false;
        dirty = false;
        toast("ok", t("state.saved"));
        await reload();
      } catch (e) {
        const msg = e instanceof Error ? e.message : String(e);
        viewBody.prepend(errorState(t("error.save_failed"), msg));
      }
      return;
    }
    if (editKind === "json") {
      const err = validateJson(editContent);
      if (err) {
        viewBody.prepend(errorState(t("error.invalid_json"), err));
        return;
      }
    }
    try {
      await api.write(entry.name || "", editContent);
      editing = false;
      dirty = false;
      toast("ok", t("state.saved"));
      await reload();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      viewBody.prepend(errorState(t("error.save_failed"), msg));
    }
  }

  async function discard() {
    const ok = await confirmDialog(t("files.discard_confirm_title"), t("files.lose_edits"), { confirmText: t("action.discard"), danger: true });
    if (!ok) return;
    editing = false;
    dirty = false;
    await renderView();
  }

  async function download(entry: ResourceEntry) {
    try {
      const r = await api.read(entry.uri);
      if (r.blob) {
        const url = blobURL(r.blob, r.mimeType || "application/octet-stream");
        const a = el("a", { href: url, download: (entry.name || "").split("/").pop() || "file" }) as HTMLAnchorElement;
        a.click();
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      toast("danger", t("error.load_failed"), msg);
    }
  }

  async function reload() {
    const res = await api.resources();
    groups = res.namespaces || [];
    files = (res.resources || []).filter((r) => r.uri.startsWith("runvm://user/") || r.uri.startsWith("runvm://resources/"));
    renderTree();
    renderList();
    renderCrumb();
    await renderView();
  }

  // --- upload (user/ only) ---

  function uploadTarget(name: string): string {
    const rel = relPath();
    return rel ? `${rel}/${name}` : name;
  }

  // --- toolbar actions: search, view toggle, new folder ---

  searchInput.addEventListener("input", () => {
    query = searchInput.value;
    renderList();
  });

  viewListBtn.addEventListener("click", () => setView("list"));
  viewIconsBtn.addEventListener("click", () => setView("icons"));

  newFolderBtn.addEventListener("click", () => newFolder());

  uploadBtn.addEventListener("click", () => fileInput.click());
  fileInput.addEventListener("change", async () => {
    const list = Array.from(fileInput.files || []);
    fileInput.value = "";
    for (const f of list) {
      const target = uploadTarget(f.name);
      try {
        await api.upload(f, target);
        toast("ok", t("state.saved"), `runvm://user/${target}`);
      } catch (e) {
        const msg = e instanceof Error ? e.message : String(e);
        toast("danger", t("error.upload_failed"), msg);
      }
    }
    await reload();
  });

  // drag & drop onto the file list
  listBody.addEventListener("dragover", (e) => {
    e.preventDefault();
    listBody.classList.add("drag-over");
  });
  listBody.addEventListener("dragleave", () => listBody.classList.remove("drag-over"));
  listBody.addEventListener("drop", async (e) => {
    e.preventDefault();
    listBody.classList.remove("drag-over");
    if (currentRoot() !== USER_ROOT) {
      toast("danger", t("files.drag_disabled"));
      return;
    }
    const items = Array.from(e.dataTransfer?.files || []);
    for (const f of items) {
      const target = uploadTarget(f.name);
      try {
        await api.upload(f, target);
        toast("ok", t("state.saved"), `runvm://user/${target}`);
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        toast("danger", t("error.upload_failed"), msg);
      }
    }
    await reload();
  });

  upBtn.addEventListener("click", () => {
    if (!cwd || cwd === USER_ROOT || cwd === RES_ROOT) {
      setCwd("");
      return;
    }
    const i = cwd.lastIndexOf("/");
    setCwd(i >= 0 ? cwd.slice(0, i) : "");
  });

  // --- init ---

  const timer = setInterval(() => {
    if (!document.body.contains(root)) clearInterval(timer);
  }, 1000);

  void (async () => {
    try {
      const res = await api.resources();
      groups = res.namespaces || [];
      files = (res.resources || []).filter((r) => r.uri.startsWith("runvm://user/") || r.uri.startsWith("runvm://resources/"));
      renderTree();
      renderCrumb();
      renderList();
      await renderView();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      viewBody.replaceChildren(errorState(t("error.load_failed"), msg));
    }
  })();

  return root;
}

function validateJson(text: string): string | null {
  try {
    JSON.parse(text);
    return null;
  } catch (e) {
    const msg = e instanceof Error ? e.message : String(e);
    const m = msg.match(/position\s+(\d+)/i);
    if (m) {
      const pos = Number(m[1]);
      const before = text.slice(0, pos);
      const line = before.split("\n").length;
      const col = pos - (before.lastIndexOf("\n") + 1) + 1;
      return `${t("error.json_line", { line, col })} · ${msg}`;
    }
    return msg;
  }
}
