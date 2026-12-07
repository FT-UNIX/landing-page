/* Dashboard script. Optional: every page works without it.
   1. Editor: autosave to the server a few seconds after typing stops, live preview, word count.
      Offline, the text is kept in this browser and saved when the connection is back.
   2. A copy button next to read-only values (the new token, Markdown snippets). */
(function () {
  "use strict";

  function debounce(fn, ms) {
    var t;
    return function () { clearTimeout(t); t = setTimeout(fn, ms); };
  }

  function post(url, csrf, data) {
    return fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf, "Accept": "application/json" },
      body: JSON.stringify(data)
    }).then(function (r) {
      return r.json().then(function (j) { return { ok: r.ok, status: r.status, body: j }; });
    });
  }

  function editor(form) {
    var csrf = form.getAttribute("data-csrf");
    var saveURL = form.getAttribute("data-autosave");
    var renderURL = form.getAttribute("data-render");
    var state = document.getElementById("savestate");
    var preview = document.getElementById("preview");
    var words = document.getElementById("words");
    var body = form.elements.body;
    var key = "uc-draft:" + (saveURL || "new");

    function fields() {
      return {
        title: form.elements.title.value, slug: form.elements.slug.value, excerpt: form.elements.excerpt.value,
        body: body.value, tags: form.elements.tags.value, cover: parseInt(form.elements.cover.value, 10) || 0
      };
    }
    function say(text, warn) {
      if (!state) return;
      state.textContent = "";
      var s = document.createElement("span");
      s.className = warn ? "e-status__warn" : "e-status__saved";
      s.textContent = text;
      state.appendChild(s);
    }

    var render = debounce(function () {
      post(renderURL, csrf, { body: body.value }).then(function (r) {
        if (!r.ok) return;
        // The server sanitises this HTML (internal/markdown); it is the same as the blog's.
        preview.innerHTML = r.body.html;
        words.textContent = r.body.words + " words";
      }).catch(function () {});
    }, 400);

    var save = debounce(function () {
      if (!saveURL) return;
      var data = fields();
      if (!navigator.onLine) {
        try { localStorage.setItem(key, JSON.stringify(data)); } catch (e) {}
        say("offline, not saved. Your text is kept in this browser.", true);
        return;
      }
      say("saving…");
      post(saveURL, csrf, data).then(function (r) {
        if (r.ok) {
          try { localStorage.removeItem(key); } catch (e) {}
          say("saved " + r.body.saved);
        } else if (r.status === 403) {
          say("signed out. Sign in again in a new tab, then keep typing.", true);
        } else {
          say("not saved: " + (r.body.error || "error " + r.status), true);
        }
      }).catch(function () {
        try { localStorage.setItem(key, JSON.stringify(data)); } catch (e) {}
        say("offline, not saved. Your text is kept in this browser.", true);
      });
    }, 2500);

    if (saveURL) {
      say("autosave on");
      window.addEventListener("online", save);
    } else {
      say("save once to turn on autosave");
    }
    form.addEventListener("input", function (e) {
      if (e.target === body) render();
      save();
    });
    form.addEventListener("change", save);
  }

  function copyButtons() {
    var vals = document.querySelectorAll("input.c-secret__value[readonly]");
    for (var i = 0; i < vals.length; i++) {
      (function (input) {
        if (!navigator.clipboard) return;
        var b = document.createElement("button");
        b.type = "button";
        // One primary button per page: the new token's. In the media grid every card has one.
        b.className = input.closest(".m-item") ? "c-btn c-btn--sm c-btn--ghost" : "c-btn c-btn--sm";
        var label = document.createElement("span");
        var sr = document.createElement("span");
        sr.className = "u-sr";
        sr.textContent = ": " + (input.getAttribute("data-copy-name") || "value");
        label.textContent = "Copy";
        b.appendChild(label);
        b.appendChild(sr);
        b.setAttribute("aria-live", "polite");
        b.addEventListener("click", function () {
          navigator.clipboard.writeText(input.value).then(function () {
            label.textContent = "Copied";
            setTimeout(function () { label.textContent = "Copy"; }, 2000);
          });
        });
        input.insertAdjacentElement("afterend", b);
      })(vals[i]);
    }
  }

  // Write/preview tabs for narrow screens, where the design shows one pane at a time.
  // Visibility lives in design.css (.e-panes.is-preview); the script only toggles the class.
  function tabs(form) {
    var panes = form.querySelectorAll(".e-pane");
    var host = form.querySelector(".e-panes");
    if (panes.length !== 2 || !host) return;
    var list = document.createElement("div");
    list.className = "e-tabs";
    list.setAttribute("role", "tablist");
    list.setAttribute("aria-label", "Editor view");
    var names = ["write", "preview"];
    var buttons = [];
    names.forEach(function (name, i) {
      var b = document.createElement("button");
      b.type = "button";
      b.id = "tab-" + name;
      b.textContent = name;
      b.setAttribute("role", "tab");
      b.setAttribute("aria-controls", "pane-" + name);
      panes[i].id = "pane-" + name;
      panes[i].setAttribute("role", "tabpanel");
      panes[i].setAttribute("aria-labelledby", b.id);
      b.addEventListener("click", function () { show(i); });
      b.addEventListener("keydown", function (e) {
        if (e.key === "ArrowRight" || e.key === "ArrowLeft") { show(1 - i); buttons[1 - i].focus(); e.preventDefault(); }
      });
      buttons.push(b);
      list.appendChild(b);
    });
    host.parentNode.insertBefore(list, host);
    function show(i) {
      buttons.forEach(function (b, j) {
        b.setAttribute("aria-selected", String(i === j));
        b.tabIndex = i === j ? 0 : -1;
      });
      host.classList.toggle("is-preview", i === 1); // design.css shows one pane below 52rem
    }
    show(0);
  }

  // The title is a textarea so long titles wrap; it stays one line.
  function oneLineTitle(f) {
    var t = f.elements.title;
    if (!t || t.tagName !== "TEXTAREA") return;
    t.addEventListener("keydown", function (e) { if (e.key === "Enter") e.preventDefault(); });
    t.addEventListener("input", function () {
      if (/[\r\n]/.test(t.value)) t.value = t.value.replace(/[\r\n]+/g, " ");
    });
  }

  var f = document.getElementById("editor");
  if (f) { editor(f); tabs(f); oneLineTitle(f); }
  copyButtons();
})();
