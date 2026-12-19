// agentUsage serve — thin client glue for the server-rendered dashboard.
// Navigation, refresh, theme and usage-mode actions are htmx requests; this
// file only adds bearer auth, the filter box, keyboard shortcuts, the
// providers panel and browser sign-in.
(() => {
  "use strict";
  const TOKEN_KEY = "au-serve-token";
  const KEYS_HINT = "j/k move · enter open · / filter · u used/remaining · r refresh · R refresh all · t/T theme · v/V layout · p providers";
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

  // Inspect modal (card layouts open an account here).
  const closeInspect = () => { $("inspect-modal").hidden = true; };
  document.addEventListener("htmx:afterSwap", (ev) => {
    if (ev.detail.target && ev.detail.target.id === "inspect-content") {
      $("inspect-modal").hidden = false;
      $("inspect-close").focus();
    }
  });
  $("inspect-close").addEventListener("click", closeInspect);
  $("inspect-modal").addEventListener("click", (ev) => { if (ev.target === $("inspect-modal")) closeInspect(); });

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
      if (isOpen("inspect-modal")) { ev.preventDefault(); closeInspect(); }
      else if (isOpen("filter-bar")) { ev.preventDefault(); closeFilter(false); }
      else if (isOpen("providers-panel")) { ev.preventDefault(); closeProviders(); }
      else if (document.querySelector(".search.has-query")) { ev.preventDefault(); clearFilter(); }
      return;
    }
    if (isOpen("token-modal") || isOpen("filter-bar") || isOpen("inspect-modal")) return;
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return;
    const t = ev.target;
    if (t && t.matches && (t.matches("input, textarea, select") || t.isContentEditable)) return;
    switch (ev.key) {
      case "ArrowUp": case "k": click("key-prev"); break;
      case "ArrowDown": case "j": click("key-next"); break;
      case "/": ev.preventDefault(); openFilter(); break;
      case "Enter":
        if (t && t.closest && t.closest(".matrix-row")) { t.closest(".matrix-row").click(); break; }
        if (t && t.closest && t.closest("button, a")) break; // native activation
        if (($("app") || {}).dataset && $("app").dataset.layout === "matrix") {
          ev.preventDefault();
          const row = document.querySelector(".matrix-row.selected");
          if (row) row.click();
        } else if (($("app") || {}).dataset && $("app").dataset.layout !== "split") { ev.preventDefault(); click("key-inspect"); }
        break;
      case "v": click("key-layout-next"); break;
      case "V": click("key-layout-prev"); break;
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

  // Keep the selected roster item visible after keyboard navigation.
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

  // Browser sign-in for providers that support it (Claude). Delegated because
  // the providers panel is re-rendered by htmx.
  (function initSignIn() {
    const msg = (root, text, bad) => {
      const el = root.querySelector("[data-signin-msg]");
      if (!el) return;
      el.textContent = text || "";
      el.style.color = bad ? "var(--danger, #d92d20)" : "";
    };
    const postJSON = async (url, body) => {
      const res = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
        body: body || "",
        credentials: "same-origin",
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || "request failed (" + res.status + ")");
      return data;
    };

    document.body.addEventListener("click", async (ev) => {
      const btn = ev.target.closest?.("[data-signin-start]");
      if (!btn) return;
      const root = btn.closest("[data-auth]");
      // Open the tab synchronously so popup blockers allow it, then point it
      // at the authorize URL once the server has built it.
      const tab = window.open("", "_blank");
      try {
        const data = await postJSON("actions/auth/" + root.dataset.auth + "/start");
        if (tab) tab.location.href = data.url;
        else msg(root, "Popup blocked — open: " + data.url, true);
        root.querySelector("[data-signin-form]").hidden = false;
        root.querySelector("[data-signin-form] input").focus();
        if (tab) msg(root, "Approve in the new tab, then paste the code it shows.");
      } catch (err) {
        if (tab) tab.close();
        msg(root, err.message, true);
      }
    });

    // Cursor: the server runs the account's `agent login`, returns its link,
    // and the CLI stores the token once the user approves in the new tab.
    document.body.addEventListener("click", async (ev) => {
      const btn = ev.target.closest?.("[data-cursor-signin]");
      if (!btn) return;
      const note = btn.closest(".providers-row")?.querySelector("[data-cursor-msg]");
      const say = (text, bad) => { if (note) { note.textContent = text; note.style.color = bad ? "var(--danger, #d92d20)" : ""; } };
      const tab = window.open("", "_blank");
      btn.disabled = true;
      say("Starting sign-in…");
      try {
        const data = await postJSON("actions/auth/cursor/start", "account_id=" + encodeURIComponent(btn.dataset.account));
        if (tab) { tab.location.href = data.url; say("Approve in the new tab — usage updates on the next poll."); }
        else say("Popup blocked — open: " + data.url, true);
      } catch (err) {
        if (tab) tab.close();
        say(err.message, true);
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
        const body = "account_id=" + encodeURIComponent(keyForm.dataset.account) +
          "&key=" + encodeURIComponent(keyForm.querySelector("input[name=key]").value);
        try {
          await postJSON("actions/auth/key", body);
          keyForm.reset();
          note.style.color = "";
          note.textContent = "Saved. Restart the daemon/serve to pick it up.";
        } catch (err) {
          note.style.color = "var(--danger, #d92d20)";
          note.textContent = err.message;
        }
        return;
      }
      const form = ev.target.closest?.("[data-signin-form]");
      if (!form) return;
      ev.preventDefault();
      const root = form.closest("[data-auth]");
      const code = form.querySelector("input[name=code]").value;
      msg(root, "Signing in…");
      try {
        await postJSON("actions/auth/" + root.dataset.auth + "/complete", "code=" + encodeURIComponent(code));
        form.hidden = true;
        form.reset();
        const state = root.querySelector(".providers-signin-state");
        if (state) state.textContent = "✓ Signed in — quota renews automatically";
        msg(root, "Signed in. Quota updates on the next poll.");
      } catch (err) {
        msg(root, err.message, true);
      }
    });
  })();

  armToast();
})();
