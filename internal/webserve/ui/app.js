// agentUsage serve — thin client glue for the server-rendered dashboard.
// Navigation, refresh, theme and usage-mode actions are htmx requests; this
// file only adds bearer auth, the filter box, keyboard shortcuts, the
// providers panel and browser sign-in.
(() => {
  "use strict";
  const TOKEN_KEY = "au-serve-token";
  const KEYS_HINT = "j/k move · / filter · u used/remaining · r refresh · R refresh all · t/T theme · p providers";
  const $ = (id) => document.getElementById(id);
  const click = (id) => { const el = $(id); if (el) el.click(); };
  const isOpen = (id) => { const el = $(id); return Boolean(el && !el.hidden); };

  document.addEventListener("htmx:configRequest", (ev) => {
    const token = sessionStorage.getItem(TOKEN_KEY);
    if (token) ev.detail.headers.Authorization = "Bearer " + token;
  });

  // Bearer-token prompt on 401.
  document.addEventListener("htmx:responseError", (ev) => {
    if (!ev.detail.xhr || ev.detail.xhr.status !== 401) return;
    const error = $("token-error");
    error.textContent = sessionStorage.getItem(TOKEN_KEY) ? "Invalid token" : "Token required";
    error.hidden = false;
    $("token-modal").hidden = false;
    $("token-input").focus();
  });
  $("token-form").addEventListener("submit", (ev) => {
    ev.preventDefault();
    sessionStorage.setItem(TOKEN_KEY, $("token-input").value.trim());
    $("token-modal").hidden = true;
    htmx.ajax("GET", "partial/app", { target: "#app", swap: "outerHTML" });
  });

  // Toasts (#status-bar is re-rendered out-of-band on each swap).
  let toastTimer = null;
  const armToast = () => {
    clearTimeout(toastTimer);
    const sb = $("status-bar");
    if (sb && !sb.hidden && sb.textContent.trim()) toastTimer = setTimeout(() => { sb.hidden = true; }, 4000);
  };
  const showToast = (msg) => {
    const sb = $("status-bar");
    sb.textContent = msg;
    sb.hidden = false;
    armToast();
  };
  document.addEventListener("htmx:afterSettle", armToast);

  // Filter box.
  let filterBackup = "";
  const openFilter = () => {
    filterBackup = $("filter-input").value;
    $("filter-bar").hidden = false;
    $("filter-input").focus();
    $("filter-input").select();
  };
  const closeFilter = (apply) => {
    const input = $("filter-input");
    if (!apply) input.value = filterBackup;
    htmx.trigger(input, "search");
    $("filter-bar").hidden = true;
    input.blur();
  };
  const clearFilter = () => {
    $("filter-input").value = "";
    htmx.trigger($("filter-input"), "search");
  };
  $("filter-input").addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") { ev.preventDefault(); closeFilter(true); }
  });

  // Providers panel.
  const closeProviders = () => { $("providers-panel").hidden = true; };
  document.addEventListener("htmx:afterSwap", (ev) => {
    if (ev.detail.target && ev.detail.target.id === "providers-content") {
      $("providers-panel").hidden = false;
      $("providers-close").focus();
    }
  });
  $("providers-close").addEventListener("click", closeProviders);
  document.addEventListener("click", (ev) => {
    if (!ev.isTrusted || !isOpen("providers-panel")) return;
    if (ev.target.closest && (ev.target.closest("#providers-panel") || ev.target.closest("#footer-btn-providers"))) return;
    closeProviders();
  });

  // Delegated clicks for controls inside the swapped #app fragment.
  document.addEventListener("click", (ev) => {
    const t = ev.target;
    if (!t || !t.closest) return;
    if (t.closest(".btn-search-clear")) { ev.preventDefault(); clearFilter(); return; }
    if (t.closest("#search-box")) { openFilter(); return; }
    if (t.closest("#footer-btn-keys")) { showToast(KEYS_HINT); return; }
    if (t.closest("#status-bar")) { $("status-bar").hidden = true; }
  });

  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape") {
      if (isOpen("filter-bar")) { ev.preventDefault(); closeFilter(false); }
      else if (isOpen("providers-panel")) { ev.preventDefault(); closeProviders(); }
      else if (document.querySelector(".search.has-query")) { ev.preventDefault(); clearFilter(); }
      return;
    }
    if (isOpen("token-modal") || isOpen("filter-bar")) return;
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return;
    const t = ev.target;
    if (t && t.matches && (t.matches("input, textarea, select") || t.isContentEditable)) return;
    switch (ev.key) {
      case "ArrowUp": case "k": click("key-prev"); break;
      case "ArrowDown": case "j": click("key-next"); break;
      case "/": ev.preventDefault(); openFilter(); break;
      case "?": ev.preventDefault(); showToast(KEYS_HINT); break;
      case "r": click("key-refresh"); break;
      case "R": click("footer-btn-refresh-all"); break;
      case "u": case "U": click("footer-btn-mode"); break;
      case "t": click("key-theme-fwd"); break;
      case "T": click("key-theme-back"); break;
      case "p": case "P":
        if (isOpen("providers-panel")) closeProviders(); else click("footer-btn-providers");
        break;
    }
  });

  // Keep the selected row visible after keyboard navigation.
  document.addEventListener("htmx:afterSettle", () => {
    const sel = document.querySelector("#app .selected");
    if (sel) sel.scrollIntoView({ block: "nearest" });
  });

  // Provider submenu reordering: move provider groups in the Providers & boxes
  // submenu via drag handle (PointerEvents) or Up/Down switch buttons; the new order
  // persists in settings.json, cookies, and localStorage, and syncs dashboard views.
  (function providerSubmenuReorder() {
    let activeDrag = null;

    const orderFromDOM = () =>
      [...document.querySelectorAll(".providers-group")]
        .map((el) => el.dataset.provider)
        .filter(Boolean)
        .filter((id, i, arr) => arr.indexOf(id) === i);

    const updateButtonStates = () => {
      const groups = document.querySelectorAll(".providers-group");
      groups.forEach((g, idx) => {
        const upBtn = g.querySelector('.provider-move-btn[data-move="up"]');
        const downBtn = g.querySelector('.provider-move-btn[data-move="down"]');
        if (upBtn) {
          upBtn.disabled = (idx === 0);
          upBtn.setAttribute("aria-disabled", idx === 0 ? "true" : "false");
        }
        if (downBtn) {
          downBtn.disabled = (idx === groups.length - 1);
          downBtn.setAttribute("aria-disabled", idx === groups.length - 1 ? "true" : "false");
        }
      });
    };

    const flashGroup = (el) => {
      if (!el) return;
      el.classList.add("moved-highlight");
      setTimeout(() => el.classList.remove("moved-highlight"), 250);
    };

    let saveTimer = null;
    const scheduleSaveOrder = () => {
      if (saveTimer) clearTimeout(saveTimer);
      saveTimer = setTimeout(() => {
        saveTimer = null;
        saveOrder();
      }, 200);
    };

    const saveOrder = () => {
      const order = orderFromDOM();
      if (order.length < 2) return;

      const orderStr = order.join("|");
      try { localStorage.setItem("au_provider_order", orderStr); } catch {}

      const basePath = window.location.pathname.startsWith("/agentusage") ? "/agentusage" : "/";
      document.cookie = `au_provider_order=${encodeURIComponent(orderStr)}; path=${basePath}; max-age=31536000; SameSite=Lax`;

      fetch("actions/provider-order", {
        method: "POST",
        headers: {
          "Content-Type": "application/x-www-form-urlencoded",
          "X-Requested-With": "XMLHttpRequest",
        },
        body: new URLSearchParams({ order: orderStr, silent: "1" }),
      }).then(() => {
        if (window.htmx) {
          window.htmx.ajax("GET", "partial/app", { target: "#app", swap: "outerHTML" });
        }
      }).catch(() => {});
    };

    // Initial cookie sync from localStorage if needed
    try {
      const saved = localStorage.getItem("au_provider_order");
      if (saved && !document.cookie.includes("au_provider_order=")) {
        const basePath = window.location.pathname.startsWith("/agentusage") ? "/agentusage" : "/";
        document.cookie = `au_provider_order=${encodeURIComponent(saved)}; path=${basePath}; max-age=31536000; SameSite=Lax`;
      }
    } catch {}

    // Up / Down click handlers for quick and clean switching
    document.body.addEventListener("click", (ev) => {
      const btn = ev.target.closest?.(".provider-move-btn");
      if (!btn) return;
      ev.preventDefault();
      ev.stopPropagation();

      const group = btn.closest(".providers-group");
      if (!group) return;
      const dir = btn.dataset.move;
      const parent = group.parentElement;
      if (!parent) return;

      if (dir === "up") {
        const prev = group.previousElementSibling;
        if (prev && prev.classList.contains("providers-group")) {
          parent.insertBefore(group, prev);
          flashGroup(group);
          updateButtonStates();
          btn.focus();
          scheduleSaveOrder();
        }
      } else if (dir === "down") {
        const next = group.nextElementSibling;
        if (next && next.classList.contains("providers-group")) {
          parent.insertBefore(next, group);
          flashGroup(group);
          updateButtonStates();
          btn.focus();
          scheduleSaveOrder();
        }
      }
    });

    // Keyboard ArrowUp / ArrowDown support on drag handle
    document.body.addEventListener("keydown", (ev) => {
      const handle = ev.target.closest?.(".provider-drag-handle");
      if (!handle) return;
      const group = handle.closest(".providers-group");
      if (!group) return;
      const parent = group.parentElement;
      if (!parent) return;

      if (ev.key === "ArrowUp") {
        const prev = group.previousElementSibling;
        if (prev && prev.classList.contains("providers-group")) {
          ev.preventDefault();
          parent.insertBefore(group, prev);
          handle.focus();
          flashGroup(group);
          updateButtonStates();
          scheduleSaveOrder();
        }
      } else if (ev.key === "ArrowDown") {
        const next = group.nextElementSibling;
        if (next && next.classList.contains("providers-group")) {
          ev.preventDefault();
          parent.insertBefore(next, group);
          handle.focus();
          flashGroup(group);
          updateButtonStates();
          scheduleSaveOrder();
        }
      }
    });

    // PointerEvents-based dragging (works smoothly on mouse, trackpad, and touch)
    document.body.addEventListener("pointerdown", (ev) => {
      if (ev.button !== 0 && ev.pointerType === "mouse") return;
      const handle = ev.target.closest?.(".provider-drag-handle");
      if (!handle) return;

      const group = handle.closest(".providers-group");
      if (!group) return;
      const parent = group.parentElement;
      if (!parent) return;

      ev.preventDefault();
      try { handle.setPointerCapture(ev.pointerId); } catch {}

      const initialOrder = orderFromDOM().join("|");
      activeDrag = {
        pointerId: ev.pointerId,
        handle,
        group,
        parent,
        initialOrder,
        hasMoved: false,
      };

      group.classList.add("dragging");
      document.body.classList.add("is-dragging");
    });

    document.body.addEventListener("pointermove", (ev) => {
      if (!activeDrag || ev.pointerId !== activeDrag.pointerId) return;

      const { group, parent } = activeDrag;
      const groups = Array.from(parent.children).filter((el) => el.classList.contains("providers-group"));
      const idxThis = groups.indexOf(group);
      if (idxThis === -1) return;

      for (let i = 0; i < groups.length; i++) {
        const target = groups[i];
        if (target === group) continue;
        const rect = target.getBoundingClientRect();
        if (ev.clientY >= rect.top && ev.clientY <= rect.bottom) {
          const mid = rect.top + rect.height / 2;
          if (i < idxThis && ev.clientY < mid) {
            parent.insertBefore(group, target);
            activeDrag.hasMoved = true;
            updateButtonStates();
          } else if (i > idxThis && ev.clientY > mid) {
            parent.insertBefore(group, target.nextElementSibling);
            activeDrag.hasMoved = true;
            updateButtonStates();
          }
          break;
        }
      }
    });

    const finishPointerDrag = (ev) => {
      if (!activeDrag) return;
      if (ev && ev.pointerId !== activeDrag.pointerId) return;

      const { handle, group, initialOrder, hasMoved } = activeDrag;
      try { handle.releasePointerCapture(activeDrag.pointerId); } catch {}

      group.classList.remove("dragging");
      document.body.classList.remove("is-dragging");

      const newOrder = orderFromDOM().join("|");
      if (hasMoved && newOrder !== initialOrder) {
        flashGroup(group);
        scheduleSaveOrder();
      }
      updateButtonStates();
      activeDrag = null;
    };

    document.body.addEventListener("pointerup", finishPointerDrag);
    document.body.addEventListener("pointercancel", finishPointerDrag);

    // Sync button states whenever providers panel is swapped by htmx
    document.body.addEventListener("htmx:afterSwap", (ev) => {
      const target = ev.detail.target;
      if (target && (target.id === "providers-content" || target.querySelector?.(".providers-group"))) {
        updateButtonStates();
      }
    });

    // Run once on load
    updateButtonStates();
  })();

  // Re-Auth: the server starts the sign-in and returns a link. Depending on the
  // provider the user pastes a code back, enters one on the page, or just
  // approves. Delegated because the providers panel is re-rendered by htmx.
  (function initSignIn() {
    const postForm = async (url, fields) => {
      const token = sessionStorage.getItem(TOKEN_KEY);
      const res = await fetch(url, {
        method: "POST",
        headers: token ? { Authorization: "Bearer " + token } : {},
        body: new URLSearchParams(fields),
        credentials: "same-origin",
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || "request failed (" + res.status + ")");
      return data;
    };
    const say = (row, bad, ...parts) => {
      const el = row.querySelector("[data-reauth-msg]");
      el.replaceChildren(...parts);
      el.classList.toggle("bad", bad);
    };
    const make = (tag, text, props) => Object.assign(document.createElement(tag), { textContent: text }, props);

    const attempts = new WeakMap(); // row -> its latest attempt
    const finish = async (row, account, code) => {
      const attempt = {};
      attempts.set(row, attempt);
      try {
        let data = await postForm("actions/auth/finish", { account_id: account, code });
        while (data.status === "pending" && row.isConnected && attempts.get(row) === attempt) {
          data = await postForm("actions/auth/finish", { account_id: account });
        }
        if (attempts.get(row) !== attempt) return;
        if (data.status === "choose") {
          row.querySelector("[data-reauth-form]").hidden = true;
          say(row, false, "Choose a plan: ", ...data.plans.map((plan, i) =>
            make("button", plan, { type: "button", className: "providers-btn", onclick: () => { say(row, false, "Signing in…"); finish(row, account, String(i + 1)); } })));
          return;
        }
        if (data.status !== "signed_in") return;
        row.querySelector("[data-reauth-form]").hidden = true;
        say(row, false, "✓ Signed in");
        const query = new URLSearchParams({ refresh: "1", focus: account, toast: "Signed in: " + account });
        await htmx.ajax("GET", "partial/app?" + query, { target: "#app", swap: "outerHTML" });
        if (isOpen("providers-panel")) htmx.ajax("GET", "partial/providers", { target: "#providers-content", swap: "innerHTML" });
      } catch (err) {
        if (attempts.get(row) !== attempt) return;
        row.querySelector("[data-reauth-form]").hidden = true;
        say(row, true, err.message + " — click Re-Auth to try again.");
      }
    };

    document.body.addEventListener("click", async (ev) => {
      const btn = ev.target.closest?.("[data-reauth]");
      if (!btn) return;
      const row = btn.closest(".providers-row"), form = row.querySelector("[data-reauth-form]"), account = btn.dataset.account;
      // Open the tab now so popup blockers allow it, and point it at the link
      // once it's known. Codex needs its code read first, so it gets a link.
      const tab = btn.dataset.reauth === "codex" ? null : window.open("", "_blank");
      attempts.delete(row);
      form.hidden = true;
      form.reset();
      btn.disabled = true;
      say(row, false, "Starting sign-in…");
      try {
        const data = await postForm("actions/auth/start", { account_id: account });
        if (tab) tab.location.href = data.url;
        const link = make("a", "Open the sign-in page", { href: data.url, target: "_blank", rel: "noopener" });
        if (data.code) say(row, false, "Your code is ", make("b", data.code), ". ", link, " and enter it there.");
        else if (data.paste) say(row, false, "Approve in the new tab, then paste the code it shows. ", link);
        else say(row, false, "Approve in the new tab. ", link);
        form.hidden = !data.paste;
        if (data.paste) form.elements.code.focus();
        else finish(row, account, "");
      } catch (err) {
        if (tab) tab.close();
        say(row, true, err.message);
      } finally {
        btn.disabled = false;
      }
    });

    document.body.addEventListener("click", (ev) => {
      const btn = ev.target.closest?.("[data-key-start]");
      if (!btn) return;
      const form = btn.closest(".providers-row")?.querySelector("[data-key-form]");
      if (!form) return;
      form.hidden = !form.hidden;
      if (!form.hidden) form.querySelector("input").focus();
    });

    document.body.addEventListener("submit", async (ev) => {
      const keyForm = ev.target.closest?.("[data-key-form]");
      if (keyForm) {
        ev.preventDefault();
        const note = keyForm.querySelector("[data-signin-msg]");
        try {
          await postForm("actions/auth/key", { account_id: keyForm.dataset.account, key: keyForm.elements.key.value });
          keyForm.reset();
          note.style.color = "";
          note.textContent = "Saved. Restart the daemon/serve to pick it up.";
        } catch (err) {
          note.style.color = "var(--danger, #d92d20)";
          note.textContent = err.message;
        }
        return;
      }
      const form = ev.target.closest?.("[data-reauth-form]");
      if (!form) return;
      ev.preventDefault();
      const code = form.elements.code.value.trim();
      if (!code) return;
      const row = form.closest(".providers-row");
      say(row, false, "Signing in…");
      finish(row, form.dataset.account, code);
    });
  })();

  armToast();
})();
