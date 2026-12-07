/* Site script. Loaded in <head> without defer, so the saved theme applies before first paint.
   External file on purpose: the site's Content-Security-Policy blocks inline scripts.
   1. Theme switch: system / dark / light.
      The choice is shared across ft-unix.club and blog.ft-unix.club through a cookie on the parent domain
      (the server reads it too and renders <html data-theme>, so there is no flash). localStorage is a fallback
      for hosts where the cookie can't be set. "system" clears both, so the CSS media query decides.
      Without JS the switch stays hidden (CSS) and the server cookie or the OS decides.
   2. Copy button on code blocks.
   3. Image viewer for post images. */
(function () {
  var KEY = "uc-theme";
  var root = document.documentElement;
  root.classList.add("js");

  /* Parent domain for the cookie: drop the first label when the host has 3 or more (blog.ft-unix.club ->
     ft-unix.club), use the host itself when it has 2, and no Domain at all for localhost or IP addresses. */
  function cookieDomain() {
    var h = location.hostname;
    if (!h || h === "localhost" || /^[\d.]+$/.test(h) || h.indexOf(":") !== -1) return "";
    var parts = h.split(".");
    if (parts.length >= 3) parts.shift();
    return "; Domain=" + parts.join(".");
  }
  function readCookie() {
    var m = document.cookie.match(/(?:^|;\s*)uc-theme=(dark|light)(?:;|$)/);
    return m ? m[1] : "";
  }
  function writeCookie(v) {
    var secure = location.protocol === "https:" ? "; Secure" : "";
    var base = "; Path=/; SameSite=Lax" + cookieDomain() + secure;
    document.cookie = v === "system" ? KEY + "=; Max-Age=0" + base : KEY + "=" + v + "; Max-Age=31536000" + base;
  }

  function get() {
    var c = readCookie();
    if (c) return c;
    try { var l = localStorage.getItem(KEY); if (l === "dark" || l === "light") return l; } catch (e) {}
    return "system";
  }
  function save(v) {
    writeCookie(v);
    try { v === "system" ? localStorage.removeItem(KEY) : localStorage.setItem(KEY, v); } catch (e) {}
  }
  function apply(v) {
    if (v === "system") root.removeAttribute("data-theme"); else root.setAttribute("data-theme", v);
    var btns = document.querySelectorAll("[data-theme-set]");
    for (var i = 0; i < btns.length; i++) btns[i].setAttribute("aria-pressed", String(btns[i].getAttribute("data-theme-set") === v));
  }

  /* One-time move: a choice saved before the cookie existed lives only in localStorage. Copy it over. */
  if (!readCookie()) { var old = get(); if (old !== "system") writeCookie(old); }

  apply(get());
  document.addEventListener("DOMContentLoaded", function () { apply(get()); });

  document.addEventListener("click", function (e) {
    var t = e.target.closest("[data-theme-set]");
    if (t) { var v = t.getAttribute("data-theme-set"); save(v); apply(v); return; }

    var a = e.target.closest(".c-prose a");
    if (a && !e.defaultPrevented && e.button === 0 && !(e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) && openViewer(a)) {
      e.preventDefault(); return;
    }

    var b = e.target.closest(".c-copy");
    if (b && navigator.clipboard) {
      var code = b.closest(".c-code").querySelector("pre");
      navigator.clipboard.writeText(code.innerText).then(function () {
        b.textContent = "copied";
        setTimeout(function () { b.textContent = "copy"; }, 2000);
      });
    }
  });

  /* 3. Image viewer. A post image is a link to the full-size file. A plain click opens it in a dialog over the
     page instead of leaving the post; Esc, the close button or a click anywhere closes it and focus returns to
     the image. Ctrl/Cmd/Shift/middle click still open the file the normal way, and without JS the link works
     as before. Only links whose sole content is an <img> pointing at the same file count. */
  var viewer, viewerImg, viewerCap, viewerOrig, opener;
  function buildViewer() {
    viewer = document.createElement("dialog");
    viewer.className = "c-viewer";
    viewer.setAttribute("aria-label", "Image");
    var bar = document.createElement("div");
    bar.className = "c-viewer__bar";
    viewerCap = document.createElement("p");
    viewerCap.className = "c-viewer__cap";
    viewerOrig = document.createElement("a");
    viewerOrig.className = "c-viewer__orig";
    viewerOrig.target = "_blank";
    viewerOrig.rel = "noopener";
    viewerOrig.textContent = "full size";
    var close = document.createElement("button");
    close.type = "button";
    close.className = "c-viewer__close";
    close.autofocus = true;
    close.innerHTML = 'close <kbd>esc</kbd>';
    bar.appendChild(viewerCap); bar.appendChild(viewerOrig); bar.appendChild(close);
    viewerImg = document.createElement("img");
    viewerImg.className = "c-viewer__img";
    viewerImg.alt = "";
    viewer.appendChild(bar); viewer.appendChild(viewerImg);
    viewer.addEventListener("click", function (e) { if (e.target !== viewerOrig) viewer.close(); });
    viewer.addEventListener("close", function () {
      root.classList.remove("has-viewer");
      viewerImg.removeAttribute("src");
      if (opener) opener.focus();
    });
    document.body.appendChild(viewer);
  }
  function openViewer(a) {
    var img = a.children.length === 1 && a.firstElementChild.tagName === "IMG" ? a.firstElementChild : null;
    if (!img || a.textContent.trim() !== "" || img.src !== a.href) return false;
    if (typeof HTMLDialogElement !== "function") return false;
    if (!viewer) buildViewer();
    var fig = a.closest("figure"), cap = fig && fig.querySelector("figcaption");
    var text = cap ? cap.textContent.trim() : "";
    viewerImg.src = a.href;
    viewerImg.alt = img.alt;
    viewerCap.textContent = text;
    viewerCap.hidden = !text;
    viewerOrig.href = a.href;
    opener = a;
    root.classList.add("has-viewer");
    viewer.showModal();
    return true;
  }
})();
