// The browser's part of the dashboard. The server renders the page and htmx
// swaps it in. This adds the bearer token, the selected row, the keyboard,
// provider reordering and sign-in.
(() => {
  "use strict";
  const $ = (selector) => document.querySelector(selector);
  const on = (type, handler) => document.addEventListener(type, handler);
  const query = new URLSearchParams(location.search);

  // Bearer token: asked for after a 401 and kept for this tab.
  const auth = () => (sessionStorage.auToken ? { Authorization: "Bearer " + sessionStorage.auToken } : {});
  const tokenDialog = $("#token-dialog");
  on("htmx:configRequest", (ev) => Object.assign(ev.detail.headers, auth()));
  on("htmx:responseError", (ev) => {
    if (ev.detail.xhr.status !== 401 || tokenDialog.open) return;
    $("#token-error").textContent = sessionStorage.auToken ? "Invalid token" : "Token required";
    tokenDialog.showModal();
  });
  tokenDialog.addEventListener("submit", () => {
    sessionStorage.auToken = $("#token").value.trim();
    htmx.ajax("GET", "partial/app");
  });

  // The filter goes along with every request, see hx-include.
  const filter = $("#filter");
  filter.value = query.get("q") ?? localStorage.auFilter ?? "";
  filter.addEventListener("input", () => { localStorage.auFilter = filter.value; });
  const clearFilter = () => {
    filter.value = "";
    filter.dispatchEvent(new Event("input"));
  };

  // The selected row, marked here because every refresh replaces the rows.
  let selected = query.get("account") ?? localStorage.auAccount;
  const select = (step) => {
    const rows = [...document.querySelectorAll(".row")];
    const current = rows.findIndex((row) => row.dataset.account === selected);
    const row = rows[(Math.max(current, 0) + step + rows.length) % rows.length];
    rows.forEach((other) => other.classList.toggle("selected", other === row));
    if (!step || !row) return;
    selected = localStorage.auAccount = row.dataset.account;
    row.scrollIntoView({ block: "nearest" });
  };
  on("htmx:afterSwap", () => select(0));

  on("click", (ev) => {
    const row = ev.target.closest(".row");
    if (!row) return;
    selected = localStorage.auAccount = row.dataset.account;
    select(0);
  });

  const cycleTheme = (step) => {
    const list = $("#theme");
    list.selectedIndex = (list.selectedIndex + step + list.length) % list.length;
    list.dispatchEvent(new Event("change"));
  };
  const keys = {
    j: () => select(1), ArrowDown: () => select(1),
    k: () => select(-1), ArrowUp: () => select(-1),
    r: () => $(".row.selected .refresh")?.click(),
    R: () => $("#refresh-all").click(),
    u: () => $("#mode").click(),
    t: () => cycleTheme(1), T: () => cycleTheme(-1),
    p: () => $("#providers").click(),
    "/": () => { filter.focus(); filter.select(); },
    "?": () => $("#keys").togglePopover(),
  };
  on("keydown", (ev) => {
    if (ev.ctrlKey || ev.metaKey || ev.altKey || tokenDialog.open || !$("#mode")) return;
    if (ev.key === "Escape" && filter.value && !$(":popover-open")) clearFilter();
    if (ev.target === filter && (ev.key === "Escape" || ev.key === "Enter")) filter.blur();
    if (ev.target.matches("input, select")) return;
    const handle = ev.target.closest(".handle"), action = keys[ev.key] ?? keys[ev.key.toLowerCase()];
    if (!action) return;
    ev.preventDefault();
    if (handle && ev.key.startsWith("Arrow")) move(handle.closest(".group"), ev.key === "ArrowUp");
    else action();
  });

  // Reordering providers. The others move around the group, so that it keeps
  // the focus and the pointer.
  const order = () => [...document.querySelectorAll(".group")].map((group) => group.dataset.provider).join("|");
  const saveOrder = () => htmx.ajax("POST", "actions/provider-order", { values: { order: order() } });
  const move = (group, up) => {
    if (up && group.previousElementSibling) group.after(group.previousElementSibling);
    else if (!up && group.nextElementSibling) group.before(group.nextElementSibling);
    else return;
    group.animate({ background: ["var(--border-2)", "transparent"] }, 250);
    saveOrder();
  };
  on("click", (ev) => {
    const button = ev.target.closest(".move");
    if (button) move(button.closest(".group"), button.value === "up");
  });
  on("pointerdown", (ev) => {
    const handle = ev.target.closest(".handle");
    if (!handle || ev.button) return;
    const group = handle.closest(".group"), before = order();
    const middle = (el) => { const box = el.getBoundingClientRect(); return box.top + box.height / 2; };
    handle.setPointerCapture(ev.pointerId);
    group.classList.add("dragging");
    handle.onpointermove = ({ clientY }) => {
      let other;
      while ((other = group.previousElementSibling) && clientY < middle(other)) group.after(other);
      while ((other = group.nextElementSibling) && clientY > middle(other)) group.before(other);
    };
    handle.onpointerup = handle.onpointercancel = () => {
      handle.onpointermove = handle.onpointerup = handle.onpointercancel = null;
      group.classList.remove("dragging");
      if (order() !== before) saveOrder();
    };
  });

  // Add a box: the server creates the profile, and the new row's Re-Auth
  // below then signs it in.
  const setup = $("#box-setup");
  if (setup) {
    const form = $("#box-form"), status = $("#box-status"), submit = form.querySelector("button[type=submit]");
    const say = (text, bad) => { status.textContent = text; status.classList.toggle("crit", bad); };
    const toggle = () => {
      setup.hidden = !setup.hidden;
      $("#box-add").setAttribute("aria-expanded", String(!setup.hidden));
      if (setup.hidden) { form.reset(); $("#box-add").focus(); }
      else { say("Creates a separate profile on the dashboard server."); form.elements.provider.focus(); }
    };
    $("#box-add").addEventListener("click", toggle);
    $("#box-close").addEventListener("click", toggle);
    form.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      submit.disabled = true;
      say("Creating box…");
      try {
        const res = await fetch("actions/boxes/add", { method: "POST", headers: auth(), body: new URLSearchParams(new FormData(form)) });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || "request failed (" + res.status + ")");
        say("Created " + data.id + ". Starting sign-in…");
        htmx.ajax("GET", "partial/providers", { swap: "none" });
        // The new row arrives with the providers refresh; start its sign-in then.
        for (let i = 0; i < 40; i++) {
          const btn = document.querySelector(`[data-account="${CSS.escape(data.id)}"] [data-reauth]`);
          if (btn) { toggle(); btn.scrollIntoView({ block: "nearest" }); btn.click(); return; }
          await new Promise((done) => setTimeout(done, 250));
        }
        say("Created " + data.id + ". Use Re-Auth on its row to sign in.");
      } catch (err) {
        say(err.message, true);
      } finally {
        submit.disabled = false;
      }
    });
  }

  // Re-Auth: the server starts the sign-in and returns a link. Depending on the
  // provider, the user pastes a code back, enters one there, or just approves.
  const post = async (step, fields) => {
    const res = await fetch("actions/auth/" + step, { method: "POST", headers: auth(), body: new URLSearchParams(fields) });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || "request failed (" + res.status + ")");
    return data;
  };
  const make = (tag, text, props) => Object.assign(document.createElement(tag), { textContent: text }, props);
  const say = (form, state, ...parts) => {
    form.hidden = false;
    form.dataset.state = state; // "paste" shows the code field, "bad" is red
    form.querySelector("output").replaceChildren(...parts);
  };
  const finish = async (form, code) => {
    const attempt = (form.attempt = {}), account_id = form.dataset.account;
    const current = () => form.isConnected && form.attempt === attempt;
    try {
      let data = await post("finish", { account_id, code });
      while (data.status === "pending" && current()) data = await post("finish", { account_id });
      if (!current()) return;
      if (data.status === "choose") {
        const choose = (i) => () => { say(form, "", "Signing in…"); finish(form, i + 1); };
        say(form, "", "Choose a plan: ", ...data.plans.map((plan, i) => make("button", plan, { type: "button", className: "btn", onclick: choose(i) })));
        return;
      }
      say(form, "", "✓ Signed in");
      await htmx.ajax("GET", "partial/app?" + new URLSearchParams({ refresh: 1, account_id, toast: "Signed in: " + account_id }));
      htmx.ajax("GET", "partial/providers", { swap: "none" });
    } catch (err) {
      if (current()) say(form, "bad", err.message + " — click Re-Auth to try again.");
    }
  };
  on("click", async (ev) => {
    const button = ev.target.closest("[data-reauth]");
    if (!button) return;
    const form = button.closest(".panel-row").querySelector(".signin");
    // Popup blockers only allow a tab that opens right away, so it gets its
    // address later. Codex shows a code to take along, so it gets a link.
    const tab = button.dataset.reauth === "codex" ? null : window.open("", "_blank");
    form.attempt = null;
    form.reset();
    button.disabled = true;
    say(form, "", "Starting sign-in…");
    try {
      const data = await post("start", { account_id: form.dataset.account });
      if (tab) tab.location.href = data.url;
      const link = make("a", "Open the sign-in page", { href: data.url, target: "_blank", rel: "noopener" });
      if (data.paste) {
        say(form, "paste", "Approve in the new tab, then paste the code it shows. ", link);
        form.elements.code.focus();
      } else {
        if (data.code) say(form, "", "Your code is ", make("b", data.code), ". ", link, " and enter it there.");
        else say(form, "", "Approve in the new tab. ", link);
        finish(form, "");
      }
    } catch (err) {
      tab?.close();
      say(form, "bad", err.message);
    } finally {
      button.disabled = false;
    }
  });
  on("submit", (ev) => {
    const form = ev.target.closest(".signin");
    if (!form) return;
    ev.preventDefault();
    const code = form.elements.code.value.trim();
    if (!code) return;
    say(form, "", "Signing in…");
    finish(form, code);
  });
})();
