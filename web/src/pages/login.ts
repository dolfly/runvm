import { el } from "../dom";
import { api, ApiError } from "../api";
import { t, lang, setLang } from "../i18n";

export function renderLogin(onSuccess: () => void): HTMLElement {
  // DESIGN §7.1: after login, return to the path the user was trying to reach.
  // A `?next=` param (if a future server-side redirect adds one) wins; otherwise
  // fall back to the current deep-link path, so visiting /resources/files while
  // logged out lands you back on /resources/files after signing in.
  const next = nextPath();

  const wrap = el("div", { class: "login-wrap" });

  // Brand column (direction A): an ink panel with the brand and one positioning
  // line only. The login page must not leak server readings (version/go/
  // backends/uptime), so there is no readout block here.
  const brand = el("div", { class: "login-brand" });
  const name = el("div", { class: "login-brandname mono" });
  name.appendChild(el("span", { class: "login-logo", "aria-hidden": "true" }, "r"));
  name.appendChild(document.createTextNode("runvm"));
  brand.appendChild(name);
  brand.appendChild(el("div", { class: "login-tag" }, t("page.login.positioning")));
  brand.appendChild(el("div", { class: "login-tag-sub" }, t("page.login.positioning_sub")));
  wrap.appendChild(brand);

  // Form column.
  const form = el("div", { class: "login-form" });
  const col = el("div", { class: "login-col" });
  col.appendChild(el("h2", { class: "login-title" }, t("page.login.title")));
  col.appendChild(el("div", { class: "login-sub" }, t("page.login.sub")));

  const user = el("input", { class: "input", type: "text", autocomplete: "username", spellcheck: "false" });
  user.placeholder = t("field.username");
  const pass = el("input", { class: "input", type: "password", autocomplete: "current-password" });
  pass.placeholder = t("field.password");

  const err = el("div", { class: "login-err", role: "alert" });
  err.style.display = "none";

  const btn = el("button", { class: "btn primary login-btn" }, t("action.login"));

  const field = (label: string, input: HTMLElement): HTMLElement =>
    el("div", { class: "login-field" }, el("label", { class: "login-label" }, label), input);

  const submit = async () => {
    btn.disabled = true;
    user.disabled = true;
    pass.disabled = true;
    err.style.display = "none";
    try {
      await api.login(user.value, pass.value);
      onSuccess();
      history.replaceState(null, "", next);
      window.location.href = next; // full reload so the app boots authed on the deep link
    } catch (e) {
      const msg = e instanceof ApiError ? e.message : t("error.network");
      err.textContent = msg;
      err.style.display = "block";
      btn.disabled = false;
      user.disabled = false;
      pass.disabled = false;
      pass.focus();
    }
  };

  btn.addEventListener("click", submit);
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Enter") {
      e.preventDefault();
      submit();
    }
  };
  user.addEventListener("keydown", onKey);
  pass.addEventListener("keydown", onKey);

  col.appendChild(field(t("field.username"), user));
  col.appendChild(field(t("field.password"), pass));
  col.appendChild(btn);
  col.appendChild(err);

  // Keyboard affordances (visual, from the direction-A mockup): key names live
  // only in the <kbd> chips, never duplicated in the surrounding copy.
  const hint = el("div", { class: "login-hint" });
  hint.appendChild(el("span", {}, t("page.login.hint_enter_pre"), " ", el("span", { class: "kbd" }, "Enter"), " ", t("page.login.hint_enter_post")));
  hint.appendChild(el("span", {}, el("span", { class: "kbd" }, "Tab"), " ", t("page.login.hint_tab_post")));
  col.appendChild(hint);

  // Foot: brand + language switch.
  const foot = el("div", { class: "login-foot" });
  foot.appendChild(el("span", {}, "runvm console"));
  foot.appendChild(renderLangSwitch());
  col.appendChild(foot);

  form.appendChild(col);
  wrap.appendChild(form);
  return wrap;
}

function renderLangSwitch(): HTMLElement {
  const seg = el("div", { class: "segmented", title: t("a11y.lang_toggle") });
  const zh = el("button", { class: lang() === "zh-CN" ? "active" : "" }, "中文");
  const en = el("button", { class: lang() === "en" ? "active" : "" }, "EN");
  zh.addEventListener("click", () => setLang("zh-CN"));
  en.addEventListener("click", () => setLang("en"));
  seg.appendChild(zh);
  seg.appendChild(en);
  return seg;
}

// nextPath resolves where to send the user after a successful login (§7.1).
function nextPath(): string {
  const explicit = new URLSearchParams(window.location.search).get("next");
  if (explicit) return explicit;
  const current = window.location.pathname + window.location.search;
  if (current && current !== "/") return current;
  return "/";
}
