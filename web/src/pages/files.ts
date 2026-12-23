import { el, clear } from "../dom";
import { api, ResourceEntry, NamespaceEntry, ArchiveEntry, blobURL } from "../api";
import { t, tn } from "../i18n";
import { fmtBytes, fmtTimeShort } from "../format";
import { go } from "../router";
import { jsonTree, emptyState, errorState, pill, toast, confirmDialog, dialog } from "../ui";
import { renderMarkdown } from "../markdown";

type Kind = "image" | "json" | "md" | "text" | "doc" | "sheet" | "slides" | "pdf" | "other";

interface Tree {
  name: string;
  full: string; // namespace-qualified path, e.g. "user/docs"
  rel: string; // store-relative path, e.g. "docs"
  dir: boolean;
  uri?: string;
  children: Tree[];
}

type MenuAction =
  | "open" | "preview" | "edit" | "download" | "rename" | "copy" | "cut"
  | "paste" | "delete" | "copy-path" | "copy-uri" | "refresh" | "new-folder"
  | "upload-file" | "upload-folder" | "select-all" | "view-list" | "view-icons"
  | "extract-here" | "extract-to" | "extract-new" | "open-debug" | "compress-zip";

interface MenuItemSpec {
  sep?: boolean;
  icon?: string;
  label?: string;
  sc?: string;
  danger?: boolean;
  disabled?: boolean;
  sub?: MenuSpec | null;
  action?: MenuAction;
}

interface MenuSpec {
  head: string;
  items: MenuItemSpec[];
}

const USER_ROOT = "user";
const RES_ROOT = "resources";
const ARCHIVE_EXTS = [".zip", ".tar.gz", ".tgz", ".gz"];
const DOC_EXTS = ["docx", "xlsx", "pptx", "pdf"];

function isArchiveName(name: string): boolean {
  const n = name.toLowerCase();
  return ARCHIVE_EXTS.some((e) => n.endsWith(e));
}

function isDocName(name: string): boolean {
  const i = name.lastIndexOf(".");
  return i >= 0 && DOC_EXTS.includes(name.slice(i + 1).toLowerCase());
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

function baseName(name: string): string {
  const parts = name.split("/").filter(Boolean);
  return parts[parts.length - 1] || name;
}

function parentOf(name: string): string {
  const i = name.lastIndexOf("/");
  return i >= 0 ? name.slice(0, i) : "";
}

function fileSvg(path: string, size = 14): SVGSVGElement {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", String(size));
  svg.setAttribute("height", String(size));
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.3");
  const p = document.createElementNS("http://www.w3.org/2000/svg", "path");
  p.setAttribute("d", path);
  p.setAttribute("stroke-linecap", "round");
  p.setAttribute("stroke-linejoin", "round");
  svg.appendChild(p);
  return svg;
}

const ICON_PATHS = {
  folder: "M1.5 4.5v8.5h13V5.5H7.5l-1.5-2H1.5z",
  zip: "M2.5 2.5h11v11h-11z M6.5 2.5v2h3v-2 M8 6v1 M8 9v1 M8 12v1",
  image: "M2.5 3.5h11v9h-11z M2.5 10l3-3 3 3 2-2 3 3 M10.5 6h1",
  text: "M3.5 2.5h7l2 2v9h-9z M5.5 7h5 M5.5 9.5h5",
};

function kindIcon(kind: "dir" | "zip" | Kind, size = 14): SVGSVGElement {
  switch (kind) {
    case "dir": return fileSvg(ICON_PATHS.folder, size);
    case "zip": return fileSvg(ICON_PATHS.zip, size);
    case "image": return fileSvg(ICON_PATHS.image, size);
    default: return fileSvg(ICON_PATHS.text, size);
  }
}

export function renderFiles(): HTMLElement {
  const root = el("div", { class: "files-root" });

  // --- toolbar -----------------------------------------------------------
  const toolbar = el("div", { class: "fm-toolbar" });
  const backBtn = el("button", { class: "fm-nav" }, "←");
  const fwdBtn = el("button", { class: "fm-nav" }, "→");
  const upBtn = el("button", { class: "fm-nav", title: ".." }, "↑");
  const crumb = el("div", { class: "fm-crumb mono" });
  const searchInput = el("input", { type: "text", class: "fm-search mono", placeholder: t("files.search_placeholder") }) as HTMLInputElement;
  const searchBox = el("div", { class: "fm-search-wrap" },
    el("span", { class: "ic" }, "⌕"),
    searchInput,
    el("kbd", { class: "kbd" }, "/"),
  );
  const viewSeg = el("div", { class: "segmented" });
  const viewListBtn = el("button", {}, t("files.view_list"));
  const viewIconsBtn = el("button", {}, t("files.view_icons"));
  viewSeg.appendChild(viewListBtn);
  viewSeg.appendChild(viewIconsBtn);
  const newBtn = el("button", { class: "btn ghost sm" }, "▾ " + t("files.new_btn"));
  const uploadBtn = el("button", { class: "btn primary sm" }, "↑ " + t("action.upload"));
  const fileInput = el("input", { type: "file", multiple: "true", style: "display:none" }) as HTMLInputElement;
  const dirInput = el("input", { type: "file", style: "display:none" }) as HTMLInputElement;
  dirInput.setAttribute("webkitdirectory", "");
  toolbar.appendChild(backBtn);
  toolbar.appendChild(fwdBtn);
  toolbar.appendChild(upBtn);
  toolbar.appendChild(crumb);
  toolbar.appendChild(el("span", { class: "spacer" }));
  toolbar.appendChild(searchBox);
  toolbar.appendChild(viewSeg);
  toolbar.appendChild(newBtn);
  toolbar.appendChild(uploadBtn);
  root.appendChild(toolbar);

  // --- columns -----------------------------------------------------------
  const cols = el("div", { class: "fm-cols" });
  const treePane = el("div", { class: "fm-tree" });
  const treeEl = el("div", { class: "fm-tree-body" });
  treePane.appendChild(el("div", { class: "fm-tree-root" }, t("files.tree_root")));
  treePane.appendChild(treeEl);
  const listPane = el("div", { class: "fm-list" });
  const listHead = el("div", { class: "fm-list-head" });
  const listBody = el("div", { class: "fm-list-body" });
  const dropOverlay = el("div", { class: "fm-drop" },
    el("div", { class: "fm-drop-box" },
      kindIcon("dir", 24),
      el("div", { class: "fm-drop-title" }, t("files.drop_title")),
      el("div", { class: "fm-drop-desc mono" }, ""),
    ),
  );
  listPane.appendChild(listHead);
  listPane.appendChild(listBody);
  listPane.appendChild(dropOverlay);
  const viewPane = el("div", { class: "fm-view" });
  const viewBar = el("div", { class: "fm-view-head" });
  const viewBody = el("div", { class: "fm-view-body" });
  viewPane.appendChild(viewBar);
  viewPane.appendChild(viewBody);
  cols.appendChild(treePane);
  cols.appendChild(listPane);
  cols.appendChild(viewPane);
  root.appendChild(cols);

  // --- status bar --------------------------------------------------------
  const statusBar = el("div", { class: "fm-status" });
  root.appendChild(statusBar);

  // --- context menu ------------------------------------------------------
  const menu = el("div", { class: "fm-menu" });
  const submenu = el("div", { class: "fm-menu" });
  root.appendChild(menu);
  root.appendChild(submenu);

  let view: "list" | "icons" = new URLSearchParams(window.location.search).get("view") === "icons" ? "icons" : "list";
  let query = "";
  let files: ResourceEntry[] = [];
  let groups: NamespaceEntry[] = [];
  let cwd = new URLSearchParams(window.location.search).get("path") || USER_ROOT;
  let selectedSystem: string | null = null;
  let lastSelected: string | null = null;
  let selection = new Set<string>();
  let dirSet = new Set<string>();
  let clipboard: { mode: "copy" | "cut"; paths: string[] } | null = null;
  let renaming: string | null = null;
  let editing = false;
  let dirty = false;
  let editContent = "";
  let editKind: Kind = "text";
  let statePill: HTMLElement | null = null;
  let archiveName: string | null = null;
  let archiveSelected: string | null = null;
  let docParas: string[] = [];
  let docGrid: string[][] = [];
  const navHistory: string[] = [];
  let navIndex = -1;

  // --- data / navigation helpers ------------------------------------------

  function filesUnder(rootName: string): ResourceEntry[] {
    return files.filter((f) => f.uri.startsWith(`runvm://${rootName}/`));
  }

  function currentRoot(): string {
    return cwd === RES_ROOT || cwd.startsWith(RES_ROOT + "/") ? RES_ROOT : USER_ROOT;
  }

  function isWritableRoot(): boolean {
    return currentRoot() === USER_ROOT;
  }

  function relPath(): string {
    if (cwd === "" || cwd === USER_ROOT || cwd === RES_ROOT) return "";
    const i = cwd.indexOf("/");
    return i >= 0 ? cwd.slice(i + 1) : "";
  }

  function scopedFiles(): ResourceEntry[] {
    return filesUnder(currentRoot());
  }

  function rebuildDirSet() {
    dirSet = new Set<string>();
    for (const f of files) {
      const name = f.name || "";
      if (f.dir) {
        dirSet.add(name);
        continue;
      }
      const segs = name.split("/");
      let acc = "";
      for (let i = 0; i < segs.length - 1; i++) {
        acc = acc ? acc + "/" + segs[i] : segs[i];
        dirSet.add(acc);
      }
    }
  }

  function isDirPath(path: string): boolean {
    return dirSet.has(path);
  }

  function uriFor(storePath: string): string {
    return storePath ? `runvm://${currentRoot()}/${storePath}` : `runvm://${currentRoot()}`;
  }

  function storeRelFromUri(uri: string): string | null {
    const m = /^runvm:\/\/(?:user|resources)\/(.+)$/.exec(uri);
    return m ? m[1] : null;
  }

  function syncURL(params: URLSearchParams) {
    window.history.replaceState(null, "", `/resources/files?${params.toString()}`);
  }

  function buildTree(rootName: string): Tree[] {
    const roots: Tree[] = [];
    const ensure = (nodes: Tree[], seg: string, rel: string, dir: boolean, uri?: string): Tree => {
      let n = nodes.find((x) => x.name === seg && x.dir === dir);
      if (!n) {
        n = { name: seg, full: rel ? `${rootName}/${rel}` : rootName, rel, dir, uri, children: [] };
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
        const isLast = i === segs.length - 1;
        const isDir = f.dir === true || !isLast;
        if (isDir) cur = ensure(cur, seg, acc, true).children;
        else ensure(cur, seg, acc, false, f.uri);
      });
    }
    const sortNodes = (nodes: Tree[]) => {
      nodes.sort((a, b) => (a.dir === b.dir ? a.name.localeCompare(b.name) : a.dir ? -1 : 1));
      for (const n of nodes) if (n.dir) sortNodes(n.children);
    };
    sortNodes(roots);
    return roots;
  }

  // --- context menu --------------------------------------------------------

  function menuSep(): MenuItemSpec {
    return { sep: true };
  }

  function menuForDir(writable: boolean): MenuSpec {
    const items: MenuItemSpec[] = [
      { icon: "↗", label: t("files.menu.open"), sc: "Enter", action: "open" },
    ];
    if (writable) {
      items.push(
        { icon: "+", label: t("files.menu.new_folder"), sc: "⇧⌘N", action: "new-folder" },
        { icon: "↑", label: t("files.menu.upload_file"), action: "upload-file" },
      );
    }
    items.push(menuSep());
    if (writable) {
      items.push(
        { icon: "F2", label: t("files.menu.rename"), sc: "F2", action: "rename" },
        { icon: "C", label: t("files.menu.copy"), sc: "⌘C", action: "copy" },
        { icon: "X", label: t("files.menu.cut"), sc: "⌘X", action: "cut" },
        { icon: "V", label: t("files.menu.paste"), sc: "⌘V", action: "paste", disabled: !clipboard },
        { icon: "", label: t("files.menu.delete"), sc: "Del", danger: true, action: "delete" },
      );
    }
    items.push(menuSep());
    if (writable) {
      items.push({ icon: "z", label: t("files.menu.compress"), sc: t("files.menu.postponed"), disabled: true, action: "compress-zip" });
    }
    items.push(
      { icon: "c", label: t("files.menu.copy_path"), action: "copy-path" },
      { icon: "u", label: t("files.menu.copy_uri"), action: "copy-uri" },
      menuSep(),
      { icon: "r", label: t("files.menu.refresh"), sc: "⌘R", action: "refresh" },
    );
    if (!writable) {
      items.push(
        menuSep(),
        { icon: "+", label: t("files.menu.new_folder"), disabled: true, action: "new-folder" },
        { icon: "↑", label: t("files.menu.upload_file"), disabled: true, action: "upload-file" },
        { icon: "", label: t("files.menu.delete"), disabled: true, action: "delete" },
      );
    }
    return { head: writable ? t("files.menu.head_dir_writable") : t("files.menu.head_dir_readonly"), items };
  }

  function menuForDoc(entry: ResourceEntry, writable: boolean): MenuSpec {
    return {
      head: baseName(entry.name || ""),
      items: [
        { icon: "↗", label: t("files.menu.open"), sc: "Enter", action: "open" },
        { icon: "▸", label: t("files.menu.preview"), sc: "⌘P", action: "preview" },
        { icon: "✎", label: t("files.menu.edit"), action: "edit", disabled: !writable },
        { icon: "↓", label: t("files.menu.download"), sc: "⌘S", action: "download" },
        menuSep(),
        { icon: "F2", label: t("files.menu.rename"), sc: "F2", action: "rename", disabled: !writable },
        { icon: "C", label: t("files.menu.copy"), sc: "⌘C", action: "copy" },
        { icon: "X", label: t("files.menu.cut"), sc: "⌘X", action: "cut", disabled: !writable },
        { icon: "", label: t("files.menu.delete"), sc: "Del", danger: true, action: "delete", disabled: !writable },
        menuSep(),
        { icon: "c", label: t("files.menu.copy_path"), action: "copy-path" },
        { icon: "u", label: t("files.menu.copy_uri"), action: "copy-uri" },
      ],
    };
  }

  function menuForFile(entry: ResourceEntry, writable: boolean): MenuSpec {
    return {
      head: baseName(entry.name || ""),
      items: [
        { icon: "↗", label: t("files.menu.open"), sc: "Enter", action: "open" },
        { icon: "↓", label: t("files.menu.download"), sc: "⌘S", action: "download" },
        menuSep(),
        { icon: "F2", label: t("files.menu.rename"), sc: "F2", action: "rename", disabled: !writable },
        { icon: "C", label: t("files.menu.copy"), sc: "⌘C", action: "copy" },
        { icon: "X", label: t("files.menu.cut"), sc: "⌘X", action: "cut", disabled: !writable },
        { icon: "", label: t("files.menu.delete"), sc: "Del", danger: true, action: "delete", disabled: !writable },
        menuSep(),
        { icon: "c", label: t("files.menu.copy_path"), action: "copy-path" },
        { icon: "u", label: t("files.menu.copy_uri"), action: "copy-uri" },
      ],
    };
  }

  function menuForArchive(entry: ResourceEntry, writable: boolean): MenuSpec {
    const base = baseName(entry.name || "");
    const stem = base.replace(/\.(zip|tar\.gz|tgz|gz)$/i, "");
    const extractSub: MenuSpec = {
      head: t("files.menu.extract_to"),
      items: [
        { icon: "", label: t("files.menu.extract_current"), action: "extract-here" },
        { icon: "", label: t("files.menu.extract_new_named", { name: stem }), action: "extract-new" },
        menuSep(),
        { icon: "", label: t("files.menu.extract_other"), action: "extract-to" },
      ],
    };
    return {
      head: `${base} · ${fmtBytes(entry.size || 0)}`,
      items: [
        { icon: "↗", label: t("files.menu.open"), sc: "Enter", action: "open" },
        { icon: "⇩", label: t("files.menu.extract_here"), action: "extract-here", disabled: !writable },
        { icon: "▸", label: t("files.menu.extract_to"), sub: extractSub, action: "extract-to", disabled: !writable },
        { icon: "▸", label: t("files.menu.extract_new"), action: "extract-new", disabled: !writable },
        { icon: "↓", label: t("files.menu.download"), sc: "⌘S", action: "download" },
        menuSep(),
        { icon: "F2", label: t("files.menu.rename"), sc: "F2", action: "rename", disabled: !writable },
        { icon: "C", label: t("files.menu.copy"), sc: "⌘C", action: "copy" },
        { icon: "X", label: t("files.menu.cut"), sc: "⌘X", action: "cut", disabled: !writable },
        { icon: "", label: t("files.menu.delete"), sc: "Del", danger: true, action: "delete", disabled: !writable },
        menuSep(),
        { icon: "c", label: t("files.menu.copy_path"), action: "copy-path" },
        { icon: "u", label: t("files.menu.copy_uri"), action: "copy-uri" },
      ],
    };
  }

  function menuForSystem(): MenuSpec {
    return {
      head: t("files.menu.head_sys"),
      items: [
        { icon: "↗", label: t("files.menu.view"), sc: "Enter", action: "open" },
        { icon: "j", label: t("files.menu.open_debug"), action: "open-debug" },
        menuSep(),
        { icon: "c", label: t("files.menu.copy_path"), action: "copy-path" },
        { icon: "u", label: t("files.menu.copy_uri"), action: "copy-uri" },
        menuSep(),
        { icon: "r", label: t("files.menu.refresh"), sc: "⌘R", action: "refresh" },
      ],
    };
  }

  function menuForBlank(): MenuSpec {
    return {
      head: t("files.menu.head_blank"),
      items: [
        { icon: "+", label: t("files.menu.new_folder"), sc: "⇧⌘N", action: "new-folder", disabled: !isWritableRoot() },
        { icon: "↑", label: t("files.menu.upload_file"), action: "upload-file", disabled: !isWritableRoot() },
        { icon: "↑", label: t("files.menu.upload_folder"), action: "upload-folder", disabled: !isWritableRoot() },
        menuSep(),
        { icon: "r", label: t("files.menu.refresh"), sc: "⌘R", action: "refresh" },
        { icon: "a", label: t("files.menu.select_all"), sc: "⌘A", action: "select-all" },
        menuSep(),
        { icon: "☰", label: t("files.menu.view_list"), action: "view-list", disabled: view === "list" },
        { icon: "▦", label: t("files.menu.view_icons"), action: "view-icons", disabled: view === "icons" },
      ],
    };
  }

  function newFolderMenu(): MenuSpec {
    return {
      head: "",
      items: [
        { icon: "+", label: t("files.menu.new_folder"), action: "new-folder" },
        { icon: "↑", label: t("files.menu.upload_file"), action: "upload-file" },
        { icon: "↑", label: t("files.menu.upload_folder"), action: "upload-folder" },
      ],
    };
  }

  function renderMenuInto(container: HTMLElement, spec: MenuSpec) {
    clear(container);
    if (spec.head) container.appendChild(el("div", { class: "fm-menu-head" }, spec.head));
    for (const it of spec.items) {
      if (it.sep) {
        container.appendChild(el("div", { class: "fm-menu-sep" }));
        continue;
      }
      const row = el("div", { class: "fm-menu-item" + (it.danger ? " danger" : "") + (it.disabled ? " dis" : "") });
      row.appendChild(el("span", { class: "fm-menu-ic" }, it.icon ?? ""));
      row.appendChild(el("span", { class: "fm-menu-label" }, it.label ?? ""));
      if (it.sub) row.appendChild(el("span", { class: "fm-menu-sub" }, "▸"));
      else if (it.sc) row.appendChild(el("span", { class: "fm-menu-sc" }, it.sc));
      if (!it.disabled) {
        row.addEventListener("click", () => {
          closeMenus();
          void runAction(it.action ?? "open");
        });
        if (it.sub) row.addEventListener("mouseenter", () => openSubmenu(it.sub!, row));
      }
      container.appendChild(row);
    }
  }

  function openSubmenu(spec: MenuSpec, anchorRow: HTMLElement) {
    renderMenuInto(submenu, spec);
    const mr = menu.getBoundingClientRect();
    const ar = anchorRow.getBoundingClientRect();
    submenu.style.left = `${mr.right - 2}px`;
    submenu.style.top = `${ar.top - 4}px`;
    submenu.classList.add("on");
  }

  function closeMenus() {
    menu.classList.remove("on");
    submenu.classList.remove("on");
  }

  function showMenu(spec: MenuSpec, x: number, y: number) {
    renderMenuInto(menu, spec);
    menu.classList.add("on");
    submenu.classList.remove("on");
    const r = root.getBoundingClientRect();
    const w = 208;
    let left = x - r.left;
    let top = y - r.top;
    menu.style.left = "0px";
    menu.style.top = "0px";
    const mh = menu.offsetHeight || 0;
    if (left + w > r.width) left = r.width - w - 4;
    if (top + mh > r.height) top = r.height - mh - 4;
    menu.style.left = `${left}px`;
    menu.style.top = `${top}px`;
  }

  // --- tree ---------------------------------------------------------------

  function renderTree() {
    clear(treeEl);
    for (const g of groups) {
      if (g.kind === "readonly") {
        treeEl.appendChild(renderReadonlyGroup(g));
      } else {
        const writable = g.writable === true;
        const row = treeRow(g.name, writable, g.name, g.name);
        row.addEventListener("click", () => navigateTo(g.name));
        treeEl.appendChild(row);
        const childWrap = el("div", { class: "fm-tree-children" });
        for (const n of buildTree(g.name)) childWrap.appendChild(renderTreeNode(n, 1));
        treeEl.appendChild(childWrap);
      }
    }
  }

  function renderReadonlyGroup(g: NamespaceEntry): HTMLElement {
    const wrap = el("div");
    const row = el("div", { class: "fm-tree-row" });
    row.appendChild(el("span", { class: "fm-tree-arrow" }, "▾"));
    row.appendChild(kindIcon("dir", 14));
    row.appendChild(el("span", { class: "fm-tree-name mono" }, g.name));
    row.appendChild(el("span", { class: "fm-tree-lock" }, t("files.namespace_ro")));
    row.addEventListener("click", () => {
      const children = wrap.querySelector(".fm-tree-children") as HTMLElement;
      const open = children.style.display !== "none";
      children.style.display = open ? "none" : "";
      (row.querySelector(".fm-tree-arrow") as HTMLElement).textContent = open ? "▸" : "▾";
    });
    row.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      showMenu(menuForDir(false), e.clientX, e.clientY);
    });
    wrap.appendChild(row);
    const childWrap = el("div", { class: "fm-tree-children" });
    for (const child of g.children || []) {
      const crow = el("div", { class: "fm-tree-row dep1" });
      crow.appendChild(el("span", { class: "fm-tree-arrow" }, " "));
      crow.appendChild(fileSvg(ICON_PATHS.text, 14));
      crow.appendChild(el("span", { class: "fm-tree-name mono" }, child.name));
      crow.addEventListener("click", () => viewSystem(child.uri));
      crow.addEventListener("contextmenu", (e) => {
        e.preventDefault();
        selectedSystem = child.uri;
        showMenu(menuForSystem(), e.clientX, e.clientY);
      });
      childWrap.appendChild(crow);
    }
    wrap.appendChild(childWrap);
    return wrap;
  }

  function treeRow(name: string, writable: boolean, full: string, rel: string): HTMLElement {
    const row = el("div", { class: "fm-tree-row" + (cwd === full ? " on" : "") });
    row.appendChild(el("span", { class: "fm-tree-arrow" }, "▾"));
    row.appendChild(kindIcon("dir", 14));
    row.appendChild(el("span", { class: "fm-tree-name mono" }, name));
    if (!writable) row.appendChild(el("span", { class: "fm-tree-lock" }, t("files.namespace_ro")));
    row.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      selectPath(rel, true);
      showMenu(menuForDir(writable), e.clientX, e.clientY);
    });
    return row;
  }

  function renderTreeNode(n: Tree, depth: number): HTMLElement {
    const holder = el("div");
    const isSel = selection.has(n.rel);
    const row = el("div", { class: "fm-tree-row" + (isSel ? " on" : "") + ` dep${Math.min(depth, 3)}` });
    row.style.paddingLeft = `${depth * 14 + 8}px`;
    const arrow = el("span", { class: "fm-tree-arrow" }, n.dir ? "▾" : " ");
    row.appendChild(arrow);
    if (n.dir) row.appendChild(kindIcon("dir", 14));
    else if (isArchiveName(n.name)) row.appendChild(kindIcon("zip", 14));
    else row.appendChild(kindIcon(classify(n.name, ""), 14));
    row.appendChild(el("span", { class: "fm-tree-name mono" }, n.name));
    row.addEventListener("click", (e) => {
      if (n.dir) navigateTo(n.full);
      else if (n.uri) selectPath(n.rel, false, e.metaKey || e.ctrlKey);
    });
    row.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      if (n.dir) {
        selectPath(n.rel, true);
        showMenu(menuForDir(isWritableRoot()), e.clientX, e.clientY);
      } else {
        selectPath(n.rel, false);
        const entry = files.find((f) => f.name === n.rel);
        if (entry) showMenu(menuForEntry(entry), e.clientX, e.clientY);
      }
    });
    holder.appendChild(row);
    if (n.dir) {
      let open = true;
      const childWrap = el("div", { class: "fm-tree-children" });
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

  function menuForEntry(entry: ResourceEntry): MenuSpec {
    if (isArchiveName(entry.name || "")) return menuForArchive(entry, entry.writable === true);
    if (isDocName(entry.name || "")) return menuForDoc(entry, entry.writable === true);
    return menuForFile(entry, entry.writable === true);
  }

  // --- selection / navigation ---------------------------------------------

  function selectPath(storePath: string, isDir: boolean, toggle = false) {
    if (toggle) {
      if (selection.has(storePath)) selection.delete(storePath);
      else selection.add(storePath);
    } else {
      selection = new Set([storePath]);
    }
    lastSelected = storePath;
    selectedSystem = null;
    editing = false;
    dirty = false;
    archiveName = null;
    archiveSelected = null;
    if (!isDir && !toggle) {
      const params = new URLSearchParams(window.location.search);
      params.set("path", cwd);
      params.set("file", uriFor(storePath));
      syncURL(params);
    }
    renderTree();
    renderList();
    renderStatus();
    void renderView();
  }

  function navigateTo(dir: string, record = true) {
    if (record && dir !== cwd) {
      navHistory.splice(navIndex + 1);
      navHistory.push(dir);
      navIndex = navHistory.length - 1;
    }
    cwd = dir;
    selectedSystem = null;
    lastSelected = null;
    selection = new Set();
    renaming = null;
    archiveName = null;
    archiveSelected = null;
    editing = false;
    dirty = false;
    const params = new URLSearchParams(window.location.search);
    params.set("path", dir);
    params.delete("file");
    syncURL(params);
    renderTree();
    renderList();
    renderCrumb();
    renderStatus();
    syncNavButtons();
    void renderView();
  }

  function syncNavButtons() {
    backBtn.classList.toggle("dis", navIndex <= 0);
    fwdBtn.classList.toggle("dis", navIndex >= navHistory.length - 1);
  }

  function viewSystem(uri: string) {
    selectedSystem = uri;
    lastSelected = null;
    selection = new Set();
    renaming = null;
    editing = false;
    dirty = false;
    archiveName = null;
    archiveSelected = null;
    renderTree();
    renderList();
    renderStatus();
    void renderView();
  }

  // --- list ---------------------------------------------------------------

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
      if (f.dir === true) {
        dirs.add(rest);
        continue;
      }
      direct.push(f);
    }
    return { dirs: [...dirs].sort(), files: direct };
  }

  function storePathOfChild(child: string): string {
    const rel = relPath();
    return rel ? `${rel}/${child}` : child;
  }

  function dirEntryFor(storePath: string): ResourceEntry | undefined {
    return files.find((f) => f.dir === true && f.name === storePath);
  }

  function renderList() {
    clear(listBody);
    const inUser = isWritableRoot();
    uploadBtn.style.display = inUser ? "" : "none";
    newBtn.style.display = inUser ? "" : "none";

    if (cwd === "") {
      listBody.appendChild(emptyState("▤", t("nav.resources"), t("files.pick_namespace")));
      renderListHead(0, 0);
      return;
    }
    const { dirs, files: direct } = directChildren();
    const q = query.trim().toLowerCase();
    const dirsFiltered = q ? dirs.filter((d) => d.toLowerCase().includes(q)) : dirs;
    const filesFiltered = q ? direct.filter((f) => (f.name || "").toLowerCase().includes(q)) : direct;
    const total = dirsFiltered.length + filesFiltered.length;
    renderListHead(dirsFiltered.length, total);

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

    if (view === "icons") renderIconList(dirsFiltered, filesFiltered);
    else renderTableList(dirsFiltered, filesFiltered);
  }

  function renderListHead(dirs: number, total: number) {
    clear(listHead);
    const label = cwd ? cwd.split("/").filter(Boolean).join(" / ") || "runvm://" : "runvm://";
    listHead.appendChild(el("span", { class: "fm-list-title" }, label));
    listHead.appendChild(el("span", { class: "fm-list-meta mono" }, t("files.items_dirs", { n: total, m: dirs })));
    listHead.appendChild(el("span", { class: "spacer" }));
    listHead.appendChild(pill(isWritableRoot() ? "ok" : "outline",
      `${currentRoot()} · ${isWritableRoot() ? t("state.writable") : t("state.readonly")}`,
      { mono: true, dot: isWritableRoot() ? "ok" : undefined }));
  }

  function rowFor(dir: string, isDir: boolean, entry: ResourceEntry | undefined): HTMLElement {
    const storePath = storePathOfChild(dir);
    const selected = selection.has(storePath);
    const row = el("div", { class: "fm-item" + (selected ? " on" : "") });
    if (renaming === storePath) {
      const input = el("input", { type: "text", class: "fm-rename-input mono" }) as HTMLInputElement;
      input.value = baseName(storePath);
      input.addEventListener("keydown", (e) => {
        e.stopPropagation();
        if (e.key === "Enter") void commitRename(storePath, input.value.trim());
        else if (e.key === "Escape") { renaming = null; renderList(); }
      });
      input.addEventListener("blur", () => {
        if (renaming === storePath) void commitRename(storePath, input.value.trim());
      });
      row.appendChild(input);
      return row;
    }
    if (isDir) {
      row.appendChild(kindIcon("dir", 14));
      row.appendChild(el("span", { class: "fm-item-name mono" }, dir + "/"));
      row.appendChild(el("span", { class: "fm-item-sz" }, ""));
      row.appendChild(el("span", { class: "fm-item-mt" }, entry?.mod_time ? fmtTimeShort(entry.mod_time) : "—"));
    } else if (entry) {
      row.appendChild(kindIcon(isArchiveName(entry.name || "") ? "zip" : classify(entry.name || "", entry.mimeType || ""), 14));
      row.appendChild(el("span", { class: "fm-item-name mono" }, baseName(entry.name || "")));
      row.appendChild(el("span", { class: "fm-item-sz" }, fmtBytes(entry.size || 0)));
      row.appendChild(el("span", { class: "fm-item-mt" }, entry.mod_time ? fmtTimeShort(entry.mod_time) : "—"));
    }
    row.addEventListener("click", (e) => {
      const toggle = e.metaKey || e.ctrlKey;
      if (isDir) {
        if (toggle) { selectPath(storePath, true, true); return; }
        navigateTo(cwd ? `${cwd}/${dir}` : dir);
      } else if (entry) {
        selectPath(storePath, false, toggle);
      }
    });
    row.addEventListener("dblclick", () => {
      if (isDir) navigateTo(cwd ? `${cwd}/${dir}` : dir);
      else if (entry) void openEntry(entry);
    });
    row.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      if (isDir) {
        selectPath(storePath, true);
        showMenu(menuForDir(isWritableRoot()), e.clientX, e.clientY);
      } else if (entry) {
        selectPath(storePath, false);
        showMenu(menuForEntry(entry), e.clientX, e.clientY);
      }
    });
    return row;
  }

  function renderTableList(dirs: string[], filesList: ResourceEntry[]) {
    const list = el("div", { class: "fm-items" });
    for (const d of dirs) list.appendChild(rowFor(d, true, dirEntryFor(storePathOfChild(d))));
    for (const f of filesList) list.appendChild(rowFor(baseName(f.name || ""), false, f));
    listBody.appendChild(list);
  }

  function renderIconList(dirs: string[], filesList: ResourceEntry[]) {
    const grid = el("div", { class: "fm-icons" });
    for (const d of dirs) {
      const storePath = storePathOfChild(d);
      const cell = el("div", { class: "fm-icon" + (selection.has(storePath) ? " on" : "") });
      cell.appendChild(kindIcon("dir", 28));
      cell.appendChild(el("span", { class: "fm-icon-name mono" }, d));
      cell.addEventListener("click", (e) => {
        if (e.metaKey || e.ctrlKey) { selectPath(storePath, true, true); return; }
        navigateTo(cwd ? `${cwd}/${d}` : d);
      });
      cell.addEventListener("dblclick", () => navigateTo(cwd ? `${cwd}/${d}` : d));
      cell.addEventListener("contextmenu", (e) => {
        e.preventDefault();
        selectPath(storePath, true);
        showMenu(menuForDir(isWritableRoot()), e.clientX, e.clientY);
      });
      grid.appendChild(cell);
    }
    for (const f of filesList) {
      const storePath = f.name || "";
      const cell = el("div", { class: "fm-icon" + (selection.has(storePath) ? " on" : "") });
      cell.appendChild(kindIcon(isArchiveName(storePath) ? "zip" : classify(storePath, f.mimeType || ""), 28));
      cell.appendChild(el("span", { class: "fm-icon-name mono" }, baseName(storePath)));
      cell.addEventListener("click", (e) => selectPath(storePath, false, e.metaKey || e.ctrlKey));
      cell.addEventListener("dblclick", () => void openEntry(f));
      cell.addEventListener("contextmenu", (e) => {
        e.preventDefault();
        selectPath(storePath, false);
        showMenu(menuForEntry(f), e.clientX, e.clientY);
      });
      grid.appendChild(cell);
    }
    listBody.appendChild(grid);
  }

  // --- view / edit --------------------------------------------------------

  function renderView() {
    clear(viewBar);
    clear(viewBody);
    if (selectedSystem) {
      void renderSystemView();
      return;
    }
    if (!lastSelected) {
      viewBody.appendChild(emptyState("▤", t("empty.files.title"), t("empty.files.desc")));
      return;
    }
    if (isDirPath(lastSelected)) {
      renderDirView(lastSelected);
      return;
    }
    const entry = files.find((f) => f.name === lastSelected);
    if (!entry) {
      viewBody.appendChild(errorState(t("error.not_found"), lastSelected));
      return;
    }
    void renderFileView(entry);
  }

  function renderDirView(storePath: string) {
    viewBar.appendChild(kindIcon("dir", 14));
    viewBar.appendChild(el("span", { class: "mono" }, baseName(storePath)));
    viewBar.appendChild(pill("neutral", t("files.dir_selected"), { mono: true }));
    const writable = isWritableRoot();
    viewBar.appendChild(pill(writable ? "ok" : "outline", writable ? t("state.writable") : t("state.readonly"), { dot: writable ? "ok" : undefined }));
    viewBar.appendChild(el("span", { class: "spacer" }));
    viewBar.appendChild(el("span", { class: "mute mono" }, uriFor(storePath)));
    viewBody.appendChild(emptyState("▸", baseName(storePath) + "/", t("files.dir_selected")));
  }

  async function renderFileView(entry: ResourceEntry) {
    const writable = entry.writable === true;
    let kind = classify(entry.name || "", entry.mimeType || "");
    // The document preview/edit endpoints only serve the user store; office
    // documents under the read-only resources/ namespace fall back to download.
    if (!writable && (kind === "doc" || kind === "sheet" || kind === "slides")) {
      kind = "other";
    }
    editKind = kind;

    if (isArchiveName(entry.name || "")) {
      await renderArchive(entry);
      return;
    }

    viewBar.appendChild(kindIcon(kind, 14));
    viewBar.appendChild(el("span", { class: "mono" }, baseName(entry.name || "")));
    viewBar.appendChild(pill("neutral", extOfName(entry.name || ""), { mono: true }));
    statePill = pill(writable ? "ok" : "outline", writable ? t("state.writable") : t("state.readonly"), { dot: writable ? "ok" : undefined });
    viewBar.appendChild(statePill);
    viewBar.appendChild(el("span", { class: "spacer" }));

    if (!writable) {
      viewBar.appendChild(el("span", { class: "mute" }, t("files.readonly_desc")));
    } else if (!editing && isEditableKind(kind)) {
      viewBar.appendChild(el("button", { class: "btn ghost sm", onclick: () => void enterEdit() }, t("action.edit")));
    }
    if (!editing && isDownloadableKind(kind)) {
      viewBar.appendChild(el("button", { class: "btn ghost sm", onclick: () => void download(entry) }, t("action.download")));
    }
    if (editing) {
      viewBar.appendChild(el("button", { class: "btn primary sm", onclick: () => void save() }, t("action.save")));
      viewBar.appendChild(el("button", { class: "btn ghost sm", onclick: () => void discard() }, t("action.discard")));
    }

    try {
      if (kind === "doc" || kind === "sheet" || kind === "slides") {
        if (editing) renderDocEditor(kind);
        else await renderDocPreview(entry);
      } else {
        const r = await api.read(entry.uri);
        if (kind === "image") {
          if (r.blob) {
            const holder = el("div", { class: "img-preview" });
            holder.appendChild(el("img", { src: blobURL(r.blob, r.mimeType || "image/png"), decoding: "async" }));
            viewBody.appendChild(holder);
          }
        } else if (kind === "pdf") {
          if (r.blob) {
            viewBody.appendChild(el("iframe", { class: "pdf-frame", src: blobURL(r.blob, "application/pdf"), title: entry.name || "" }));
          }
        } else if (kind === "other") {
          if (r.blob) viewBody.appendChild(binaryInfo(entry));
        } else {
          const text = r.text ?? "";
          if (editing) renderEditor(text);
          else if (kind === "json") {
            try {
              viewBody.appendChild(jsonTree(JSON.parse(text)));
            } catch {
              viewBody.appendChild(errorState(t("error.invalid_json"), ""));
            }
          } else if (kind === "md") {
            const prose = el("div", { class: "prose" });
            prose.innerHTML = renderMarkdown(text);
            viewBody.appendChild(prose);
          } else {
            viewBody.appendChild(el("pre", { class: "codeblock" }, text));
          }
        }
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      viewBody.appendChild(errorState(t("error.load_failed"), msg));
    }
  }

  async function renderSystemView() {
    let ns: { uri: string; description?: string } | null = null;
    for (const g of groups) {
      const child = (g.children || []).find((c) => c.uri === selectedSystem);
      if (child) { ns = child; break; }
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
  }

  async function renderArchive(entry: ResourceEntry) {
    const writable = entry.writable === true;
    archiveName = entry.name || "";
    viewBar.appendChild(kindIcon("zip", 14));
    viewBar.appendChild(el("span", { class: "mono" }, baseName(entry.name || "")));
    viewBar.appendChild(pill("neutral", extOfName(entry.name || ""), { mono: true }));
    statePill = pill(writable ? "ok" : "outline", writable ? t("state.writable") : t("state.readonly"), { dot: writable ? "ok" : undefined });
    viewBar.appendChild(statePill);
    viewBar.appendChild(el("span", { class: "spacer" }));
    if (writable && isWritableRoot()) {
      viewBar.appendChild(el("button", { class: "btn primary sm", onclick: () => void extractArchive(entry, relPath()) }, t("files.extract")));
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

    left.appendChild(el("div", { class: "fm-list-head" }, el("span", { class: "fm-list-meta mono" }, tn("unit.items", entries.length))));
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

  function markDirty() {
    if (dirty) return;
    dirty = true;
    if (statePill) {
      statePill.className = "pill warn";
      statePill.textContent = t("state.dirty");
    }
  }

  async function enterEdit() {
    const entry = files.find((f) => f.name === lastSelected);
    if (!entry) return;
    const kind = classify(entry.name || "", entry.mimeType || "");
    if (!isEditableKind(kind)) {
      toast("danger", t("files.write_disabled"));
      return;
    }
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
    const ta = el("textarea", { class: "textarea mono files-editor", spellcheck: "false" });
    ta.value = docParas.join("\n");
    ta.addEventListener("input", () => {
      docParas = ta.value.split("\n");
      markDirty();
    });
    viewBody.appendChild(ta);
  }

  async function save() {
    const entry = files.find((f) => f.name === lastSelected);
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
        const a = el("a", { href: url, download: baseName(entry.name || "") || "file" }) as HTMLAnchorElement;
        a.click();
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      toast("danger", t("error.load_failed"), msg);
    }
  }

  async function extractArchive(entry: ResourceEntry, dest: string) {
    try {
      const r = await api.archiveExtract(entry.name || "", dest);
      toast("ok", t("state.saved"), t("files.extracted_n", { n: r.extracted }));
      archiveName = null;
      archiveSelected = null;
      await reload();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      toast("danger", t("error.save_failed"), msg);
    }
  }

  // --- write operations ---------------------------------------------------

  async function newFolder() {
    if (!isWritableRoot()) {
      toast("danger", t("files.write_disabled"));
      return;
    }
    const input = el("input", { class: "input mono", placeholder: t("files.new_folder_placeholder"), style: "width:100%;" }) as HTMLInputElement;
    const name = await new Promise<string | null>((resolve) => {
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
  }

  function uploadTargetFor(f: File): string {
    const rel = relPath();
    const base = (f as File & { webkitRelativePath?: string }).webkitRelativePath || f.name;
    return rel ? `${rel}/${base}` : base;
  }

  async function uploadFiles(list: File[]) {
    if (!isWritableRoot()) {
      toast("danger", t("files.write_disabled"));
      return;
    }
    const rel = relPath();
    let ok = 0;
    for (const f of list) {
      const target = uploadTargetFor(f);
      try {
        await api.upload(f, target);
        ok++;
      } catch (e) {
        const msg = e instanceof Error ? e.message : String(e);
        toast("danger", t("error.upload_failed"), msg);
      }
    }
    if (ok > 0) toast("ok", t("state.saved"), t("files.uploaded_n", { n: ok, path: rel ? `runvm://user/${rel}` : "runvm://user" }));
    await reload();
  }

  async function renameSelected() {
    if (!lastSelected) return;
    if (!isWritableRoot()) {
      toast("danger", t("files.write_disabled"));
      return;
    }
    const storePath = lastSelected;
    const parent = parentOf(storePath);
    const targetCwd = parent ? `${currentRoot()}/${parent}` : currentRoot();
    if (cwd !== targetCwd) navigateTo(targetCwd);
    if (view !== "list") setView("list");
    renaming = storePath;
    renderList();
    const input = listBody.querySelector<HTMLInputElement>(".fm-rename-input");
    if (input) {
      const extIdx = input.value.lastIndexOf(".");
      input.focus();
      input.setSelectionRange(0, extIdx > 0 ? extIdx : input.value.length);
    }
  }

  async function commitRename(storePath: string, newBase: string) {
    if (renaming !== storePath) return;
    renaming = null;
    renderList();
    const oldBase = baseName(storePath);
    if (!newBase || newBase === oldBase) return;
    const parent = parentOf(storePath);
    const dest = parent ? `${parent}/${newBase}` : newBase;
    try {
      await api.rename(storePath, dest);
      toast("ok", t("state.saved"), `${oldBase} → ${newBase}`);
      selection = new Set([dest]);
      lastSelected = dest;
      await reload();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      toast("danger", t("error.save_failed"), msg);
    }
  }

  async function deleteSelected() {
    const paths = [...selection];
    if (!paths.length && lastSelected) paths.push(lastSelected);
    if (!paths.length) return;
    if (!isWritableRoot()) {
      toast("danger", t("files.write_disabled"));
      return;
    }
    const targetPath = `runvm://${currentRoot()}/${relPath()}`.replace(/\/$/, "");
    const body = el("div", {},
      el("p", {}, el("span", { class: "mono" }, paths.length === 1 ? baseName(paths[0]) : tn("unit.items", paths.length))),
      el("p", { class: "mute", style: "margin-top:4px" }, t("files.delete_body", { path: targetPath })),
      el("div", { class: "fm-dialog-warn" }, t("files.delete_warn")),
    );
    const ok = await confirmDialog(t("files.delete_title", { n: paths.length }), body, { confirmText: t("action.delete"), danger: true });
    if (!ok) return;
    for (const p of paths) {
      try {
        await api.remove(p);
      } catch (e) {
        const msg = e instanceof Error ? e.message : String(e);
        toast("danger", t("error.save_failed"), msg);
      }
    }
    toast("ok", t("files.deleted_n", { n: paths.length }));
    selection = new Set();
    lastSelected = null;
    await reload();
  }

  async function copySelection(mode: "copy" | "cut") {
    const paths = [...selection];
    if (!paths.length && lastSelected) paths.push(lastSelected);
    if (!paths.length) return;
    clipboard = { mode, paths };
    toast("ok", mode === "copy" ? t("files.menu.copy") : t("files.menu.cut"), tn("unit.items", paths.length));
    renderStatus();
  }

  function existingChildNames(): Set<string> {
    const { dirs, files: direct } = directChildren();
    const out = new Set<string>(dirs);
    for (const f of direct) out.add(baseName(f.name || ""));
    return out;
  }

  function uniqueChildName(base: string, existing: Set<string>): string {
    if (!existing.has(base)) return base;
    const dot = base.lastIndexOf(".");
    const stem = dot > 0 ? base.slice(0, dot) : base;
    const ext = dot > 0 ? base.slice(dot) : "";
    for (let i = 1; ; i++) {
      const cand = `${stem} (${i})${ext}`;
      if (!existing.has(cand)) return cand;
    }
  }

  async function pasteSelection() {
    if (!clipboard || !clipboard.paths.length) return;
    if (!isWritableRoot()) {
      toast("danger", t("files.write_disabled"));
      return;
    }
    const rel = relPath();
    const existing = existingChildNames();
    for (const p of clipboard.paths) {
      const base = uniqueChildName(baseName(p), existing);
      existing.add(base);
      const dest = rel ? `${rel}/${base}` : base;
      try {
        if (clipboard.mode === "copy") await api.copy(p, dest);
        else await api.move(p, dest);
      } catch (e) {
        const msg = e instanceof Error ? e.message : String(e);
        toast("danger", t("error.save_failed"), msg);
      }
    }
    toast("ok", t("state.saved"), t("files.menu.paste_n", { n: clipboard.paths.length }));
    if (clipboard.mode === "cut") clipboard = null;
    await reload();
  }

  async function copyToClipboard(kind: "path" | "uri") {
    if (lastSelected) {
      const value = kind === "uri" ? uriFor(lastSelected) : `${currentRoot()}/${lastSelected}`;
      try {
        await navigator.clipboard.writeText(value);
        toast("ok", t("a11y.copy"), value);
      } catch {
        toast("danger", t("a11y.copy"), value);
      }
    } else if (selectedSystem) {
      const value = kind === "uri" ? selectedSystem : selectedSystem.replace(/^runvm:\/\//, "");
      try {
        await navigator.clipboard.writeText(value);
        toast("ok", t("a11y.copy"), value);
      } catch {
        toast("danger", t("a11y.copy"), value);
      }
    }
  }

  async function openEntry(entry: ResourceEntry) {
    lastSelected = entry.name || "";
    await renderFileView(entry);
  }

  // --- action dispatcher --------------------------------------------------

  async function runAction(action: MenuAction) {
    switch (action) {
      case "open": {
        if (selectedSystem) { viewSystem(selectedSystem); return; }
        if (!lastSelected) return;
        if (isDirPath(lastSelected)) { navigateTo(currentRoot() + "/" + lastSelected); return; }
        const entry = files.find((f) => f.name === lastSelected);
        if (entry) await openEntry(entry);
        return;
      }
      case "preview": {
        const entry = files.find((f) => f.name === lastSelected);
        if (entry) await renderFileView(entry);
        return;
      }
      case "edit": {
        const entry = files.find((f) => f.name === lastSelected);
        if (entry && entry.writable) enterEdit();
        return;
      }
      case "download": {
        const entry = files.find((f) => f.name === lastSelected);
        if (entry) await download(entry);
        return;
      }
      case "rename": await renameSelected(); return;
      case "copy": await copySelection("copy"); return;
      case "cut": await copySelection("cut"); return;
      case "paste": await pasteSelection(); return;
      case "delete": await deleteSelected(); return;
      case "copy-path": await copyToClipboard("path"); return;
      case "copy-uri": await copyToClipboard("uri"); return;
      case "refresh": await reload(); return;
      case "new-folder": await newFolder(); return;
      case "upload-file": fileInput.click(); return;
      case "upload-folder": dirInput.click(); return;
      case "select-all": selectAll(); return;
      case "view-list": setView("list"); return;
      case "view-icons": setView("icons"); return;
      case "extract-here": {
        const entry = files.find((f) => f.name === lastSelected);
        if (entry) await extractArchive(entry, relPath());
        return;
      }
      case "extract-new": {
        const entry = files.find((f) => f.name === lastSelected);
        if (entry) {
          const stem = baseName(entry.name || "").replace(/\.(zip|tar\.gz|tgz|gz)$/i, "");
          const rel = relPath();
          await extractArchive(entry, rel ? `${rel}/${stem}` : stem);
        }
        return;
      }
      case "extract-to": {
        const entry = files.find((f) => f.name === lastSelected);
        if (!entry) return;
        const input = el("input", { class: "input mono", placeholder: t("files.extract_dest_placeholder"), style: "width:100%;" }) as HTMLInputElement;
        const dest = await new Promise<string | null>((resolve) => {
          let done = false;
          const d = dialog(t("files.extract_to_title"), input, [
            el("button", { class: "btn ghost", onclick: () => finish(null) }, t("action.cancel")),
            el("button", { class: "btn primary", onclick: () => finish(input.value.trim()) }, t("action.confirm")),
          ]);
          function finish(v: string | null) { if (done) return; done = true; d.close(); resolve(v); }
          input.focus();
          input.addEventListener("keydown", (e) => { if (e.key === "Enter") finish(input.value.trim()); });
        });
        if (dest === null) return;
        await extractArchive(entry, relPath() ? `${relPath()}/${dest}` : dest);
        return;
      }
      case "open-debug": go("/debug"); return;
      case "compress-zip": return; // postponed this phase
    }
  }

  function selectAll() {
    const { dirs, files: direct } = directChildren();
    selection = new Set<string>();
    for (const d of dirs) selection.add(storePathOfChild(d));
    for (const f of direct) selection.add(f.name || "");
    renderList();
    renderStatus();
  }

  // --- status bar / breadcrumb -------------------------------------------

  function renderStatus() {
    clear(statusBar);
    const { dirs, files: direct } = directChildren();
    const total = dirs.length + direct.length;
    statusBar.appendChild(el("span", {}, t("files.items_dirs", { n: total, m: dirs.length })));
    if (selection.size > 0) {
      const sel = el("span", {}, t("files.selected_n", { n: selection.size }));
      if (selection.size === 1) sel.appendChild(el("span", { class: "mono" }, "：" + baseName([...selection][0])));
      statusBar.appendChild(sel);
    }
    statusBar.appendChild(el("span", { class: "spacer" }));
    statusBar.appendChild(el("span", { class: "fm-status-keys" }, t("files.status_hint")));
  }

  function renderCrumb() {
    clear(crumb);
    const segs = cwd ? cwd.split("/").filter(Boolean) : [];
    const rootLink = el("span", { class: "fm-crumb-seg" }, "runvm://");
    rootLink.addEventListener("click", () => navigateTo(""));
    crumb.appendChild(rootLink);
    if (!segs.length) return;
    crumb.appendChild(el("span", { class: "fm-crumb-slash" }, "/"));
    let shown: string[];
    let skip = 0;
    if (segs.length > 3) {
      shown = [segs[0], "…", segs[segs.length - 2], segs[segs.length - 1]];
      skip = segs.length - 3;
    } else {
      shown = segs;
    }
    const targets: string[] = [];
    let acc = "";
    for (const s of segs) {
      acc = acc ? `${acc}/${s}` : s;
      targets.push(acc);
    }
    let cursor = 0;
    for (const s of shown) {
      if (s === "…") {
        crumb.appendChild(el("span", { class: "fm-crumb-fold" }, "…"));
        cursor += skip;
        crumb.appendChild(el("span", { class: "fm-crumb-slash" }, "/"));
        continue;
      }
      const seg = el("span", { class: "fm-crumb-seg mono" + (cursor === segs.length - 1 ? " cur" : "") }, segs[cursor]);
      const target = targets[cursor];
      seg.addEventListener("click", () => navigateTo(target));
      crumb.appendChild(seg);
      cursor++;
      if (cursor < segs.length) crumb.appendChild(el("span", { class: "fm-crumb-slash" }, "/"));
    }
  }

  function setView(v: "list" | "icons") {
    if (v === view) return;
    view = v;
    viewListBtn.classList.toggle("active", v === "list");
    viewIconsBtn.classList.toggle("active", v === "icons");
    const params = new URLSearchParams(window.location.search);
    params.set("view", v);
    syncURL(params);
    renderList();
  }

  // --- reload -------------------------------------------------------------

  async function reload() {
    const res = await api.resources();
    groups = res.namespaces || [];
    files = (res.resources || []).filter((r) => r.uri.startsWith("runvm://user/") || r.uri.startsWith("runvm://resources/"));
    rebuildDirSet();
    renderTree();
    renderList();
    renderCrumb();
    renderStatus();
    await renderView();
  }

  // --- events -------------------------------------------------------------

  searchInput.addEventListener("input", () => {
    query = searchInput.value;
    renderList();
  });

  viewListBtn.classList.toggle("active", view === "list");
  viewIconsBtn.classList.toggle("active", view === "icons");
  viewListBtn.addEventListener("click", () => setView("list"));
  viewIconsBtn.addEventListener("click", () => setView("icons"));

  uploadBtn.addEventListener("click", () => fileInput.click());
  fileInput.addEventListener("change", async () => {
    const list = Array.from(fileInput.files || []);
    fileInput.value = "";
    await uploadFiles(list);
  });
  dirInput.addEventListener("change", async () => {
    const list = Array.from(dirInput.files || []);
    dirInput.value = "";
    await uploadFiles(list);
  });

  newBtn.addEventListener("click", (e) => {
    e.stopPropagation();
    const r = newBtn.getBoundingClientRect();
    showMenu(newFolderMenu(), r.left, r.bottom + 4);
  });

  upBtn.addEventListener("click", () => {
    if (!cwd || cwd === USER_ROOT || cwd === RES_ROOT) {
      navigateTo("");
      return;
    }
    const i = cwd.lastIndexOf("/");
    navigateTo(i >= 0 ? cwd.slice(0, i) : "");
  });
  backBtn.addEventListener("click", () => {
    if (navIndex > 0) {
      navIndex--;
      navigateTo(navHistory[navIndex], false);
    }
  });
  fwdBtn.addEventListener("click", () => {
    if (navIndex < navHistory.length - 1) {
      navIndex++;
      navigateTo(navHistory[navIndex], false);
    }
  });

  // drag & drop upload overlay
  let dragDepth = 0;
  listPane.addEventListener("dragenter", (e) => {
    e.preventDefault();
    dragDepth++;
    showDropOverlay();
  });
  listPane.addEventListener("dragover", (e) => e.preventDefault());
  listPane.addEventListener("dragleave", () => {
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) hideDropOverlay();
  });
  listPane.addEventListener("drop", async (e) => {
    e.preventDefault();
    dragDepth = 0;
    hideDropOverlay();
    if (!isWritableRoot()) {
      toast("danger", t("files.write_disabled"));
      return;
    }
    await uploadFiles(Array.from(e.dataTransfer?.files || []));
  });

  function showDropOverlay() {
    const rel = relPath();
    const target = rel ? `runvm://${currentRoot()}/${rel}` : `runvm://${currentRoot()}`;
    const desc = dropOverlay.querySelector(".fm-drop-desc");
    if (desc) desc.textContent = t("files.drop_desc", { path: target });
    dropOverlay.classList.add("on");
  }
  function hideDropOverlay() {
    dropOverlay.classList.remove("on");
  }

  // blank-area right-click
  listBody.addEventListener("contextmenu", (e) => {
    if ((e.target as HTMLElement).closest(".fm-item, .fm-icon")) return;
    e.preventDefault();
    showMenu(menuForBlank(), e.clientX, e.clientY);
  });

  // global keyboard shortcuts (only while this page is mounted)
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      closeMenus();
      return;
    }
    const tag = (document.activeElement?.tagName || "").toLowerCase();
    if (tag === "input" || tag === "textarea" || tag === "select") return;
    const mod = e.metaKey || e.ctrlKey;
    if (mod && e.key.toLowerCase() === "a") { e.preventDefault(); selectAll(); return; }
    if (mod && e.key.toLowerCase() === "c") { e.preventDefault(); void copySelection("copy"); return; }
    if (mod && e.key.toLowerCase() === "x") { e.preventDefault(); void copySelection("cut"); return; }
    if (mod && e.key.toLowerCase() === "v") { e.preventDefault(); void pasteSelection(); return; }
    if (mod && e.key.toLowerCase() === "r") { e.preventDefault(); void reload(); return; }
    if (e.key === "F2") { e.preventDefault(); void renameSelected(); return; }
    if (e.key === "Delete") { e.preventDefault(); void deleteSelected(); return; }
    if (e.key === "Enter") {
      if (selectedSystem) { viewSystem(selectedSystem); return; }
      if (lastSelected) {
        if (isDirPath(lastSelected)) navigateTo(currentRoot() + "/" + lastSelected);
        else { const entry = files.find((f) => f.name === lastSelected); if (entry) void openEntry(entry); }
      }
      return;
    }
    if (e.key === "/") { e.preventDefault(); searchInput.focus(); }
  };
  document.addEventListener("keydown", onKey);

  // close the context menu on outside click / scroll
  document.addEventListener("mousedown", (e) => {
    if (!(e.target as HTMLElement).closest(".fm-menu")) closeMenus();
  });
  document.addEventListener("scroll", () => closeMenus(), true);

  // --- init ---------------------------------------------------------------

  const cleanup = () => {
    document.removeEventListener("keydown", onKey);
  };
  const timer = setInterval(() => {
    if (!document.body.contains(root)) {
      clearInterval(timer);
      cleanup();
    }
  }, 1000);

  void (async () => {
    try {
      const res = await api.resources();
      groups = res.namespaces || [];
      files = (res.resources || []).filter((r) => r.uri.startsWith("runvm://user/") || r.uri.startsWith("runvm://resources/"));
      rebuildDirSet();
      const fileParam = new URLSearchParams(window.location.search).get("file");
      if (fileParam) {
        const rel = storeRelFromUri(fileParam);
        if (rel !== null) lastSelected = rel;
      }
      navHistory.push(cwd);
      navIndex = 0;
      renderTree();
      renderCrumb();
      renderList();
      renderStatus();
      syncNavButtons();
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
