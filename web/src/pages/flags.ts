import { el } from "../dom";
import { api, FlagEntry } from "../api";
import { t } from "../i18n";
import { pill, errorState, dialog, toast } from "../ui";

// The flags page (§DO-719): a read of runvm://system/flags rendered as a
// table, with an edit entry only for runtime-mutable flags. Restart-required
// and locked flags (policy gates, credentials) have no write entry, matching
// the backend boundary. The edit dialog offers 确认 (apply) and 复位 (reset to
// the startup value) for every runtime flag.

export function renderFlags(): HTMLElement {
  const root = el("div", { class: "page" });
  const header = el("div", { class: "page-header" });
  const titleRow = el("div", { class: "row" });
  titleRow.appendChild(el("h1", { class: "page-title" }, t("page.flags.title")));
  titleRow.appendChild(el("span", { class: "spacer" }));
  const refreshBtn = el("button", { class: "btn ghost sm", onclick: () => void load() }, "↻ " + t("action.refresh"));
  titleRow.appendChild(refreshBtn);
  header.appendChild(titleRow);
  header.appendChild(el("div", { class: "page-sub" }, t("page.flags.subtitle")));
  root.appendChild(header);

  const body = el("div", { class: "flags-body" });
  root.appendChild(body);

  let flags: FlagEntry[] = [];

  async function load() {
    try {
      const res = await api.flags();
      flags = res.flags || [];
      draw();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      body.replaceChildren(errorState(t("error.load_failed"), msg, () => void load()));
    }
  }

  function draw() {
    body.replaceChildren();
    if (flags.length === 0) {
      body.appendChild(el("div", { class: "state" }, el("div", { class: "title" }, t("empty.flags.title"))));
      return;
    }

    const table = el("table", { class: "table" });
    table.appendChild(el("thead", {}, el("tr", {},
      el("th", {}, t("table.col.name")),
      el("th", {}, t("table.col.value")),
      el("th", {}, t("table.col.type")),
      el("th", {}, t("table.col.mutability")),
      el("th", {}, t("table.col.persistent")),
      el("th", {}, t("table.col.description")),
      el("th", {}, t("table.col.action")),
    )));
    const tbody = el("tbody");
    for (const f of flags) {
      tbody.appendChild(row(f));
    }
    table.appendChild(tbody);
    body.appendChild(table);
    body.appendChild(el("div", { class: "page-foot mono" }, "runvm://system/flags"));
  }

  function row(f: FlagEntry): HTMLElement {
    const tr = el("tr", {});
    tr.appendChild(el("td", { class: "mono" }, f.name));
    tr.appendChild(el("td", { class: "mono" }, displayValue(f)));
    tr.appendChild(el("td", { class: "mono" }, f.type));
    tr.appendChild(el("td", {}, mutabilityPill(f.mutability)));
    tr.appendChild(el("td", { class: "mute" }, f.persistent ? t("flags.persistent_yes") : t("flags.persistent_no")));
    tr.appendChild(el("td", { class: "mute" }, f.description || ""));

    const action = el("td", {});
    if (f.mutability === "runtime") {
      const edit = el("button", { class: "btn ghost sm", onclick: () => openEdit(f) }, t("action.edit"));
      action.appendChild(edit);
      if (f.startup !== undefined && f.startup !== null && String(f.startup) !== String(f.value)) {
        const resetBtn = el("button", { class: "btn link sm", onclick: () => void reset(f) }, t("flags.reset"));
        action.appendChild(resetBtn);
      }
    } else {
      action.appendChild(el("span", { class: "mute" }, "—"));
    }
    tr.appendChild(action);
    return tr;
  }

  function displayValue(f: FlagEntry): string {
    if (f.value === null || f.value === undefined) return "—";
    if (typeof f.value === "boolean") return f.value ? "true" : "false";
    return String(f.value);
  }

  function mutabilityPill(m: string): HTMLElement {
    switch (m) {
      case "runtime": return pill("ok", t("flags.mutability_runtime"), { dot: "ok" });
      case "restart": return pill("warn", t("flags.mutability_restart"));
      default: return pill("outline", t("flags.mutability_locked"));
    }
  }

  function openEdit(f: FlagEntry) {
    const input = el("input", { class: "input mono", value: displayValue(f) }) as HTMLInputElement;
    const hint = el("div", { class: "mute" }, inputHint(f));
    const body = el("div", { class: "flags-edit" },
      el("div", { class: "mono" }, f.name),
      hint,
      input,
    );

    const done = (value: unknown) => {
      d.close();
      void apply(f, value);
    };
    const d = dialog(t("flags.edit_title"), body, [
      el("button", { class: "btn ghost", onclick: () => d.close() }, t("action.cancel")),
      el("button", { class: "btn ghost", onclick: () => { input.value = displayValue({ ...f, value: f.startup }); } }, t("flags.reset")),
      el("button", { class: "btn primary", onclick: () => done(coerce(f.type, input.value)) }, t("action.confirm")),
    ]);
    input.addEventListener("keydown", (e: KeyboardEvent) => {
      if (e.key === "Enter") {
        e.preventDefault();
        done(coerce(f.type, input.value));
      }
    });
    // Focus the input once the dialog is in the document.
    setTimeout(() => input.focus(), 0);
  }

  function inputHint(f: FlagEntry): string {
    if (f.startup !== undefined && f.startup !== null) {
      return t("flags.startup_hint", { value: String(f.startup) });
    }
    return "";
  }

  function coerce(type: string, text: string): unknown {
    if (type === "int") {
      const n = Number(text);
      if (!Number.isInteger(n)) return text; // let the backend reject it with a clear message
      return n;
    }
    return text;
  }

  async function apply(f: FlagEntry, value: unknown) {
    try {
      await api.setFlag(f.name, value);
      toast("ok", t("state.saved"), f.name);
      await load();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      toast("danger", t("error.save_failed"), msg);
    }
  }

  async function reset(f: FlagEntry) {
    try {
      await api.setFlag(f.name, f.startup);
      toast("ok", t("flags.reset_ok"), f.name);
      await load();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      toast("danger", t("error.save_failed"), msg);
    }
  }

  void load();
  return root;
}
