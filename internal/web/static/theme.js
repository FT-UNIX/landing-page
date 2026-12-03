/* Site script. Loaded in <head> without defer, so the saved theme applies before first paint.
   External file on purpose: the site's Content-Security-Policy blocks inline scripts.
   1. Theme switch: system / dark / light.
      The choice is shared across ft-unix.club and blog.ft-unix.club through a cookie on the parent domain
      (the server reads it too and renders <html data-theme>, so there is no flash). localStorage is a fallback
      for hosts where the cookie can't be set. "system" clears both, so the CSS media query decides.
      Without JS the switch stays hidden (CSS) and the server cookie or the OS decides.
   2. Copy button on code blocks. */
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

    var b = e.target.closest(".c-copy");
    if (b && navigator.clipboard) {
      var code = b.closest(".c-code").querySelector("pre");
      navigator.clipboard.writeText(code.innerText).then(function () {
        b.textContent = "copied";
        setTimeout(function () { b.textContent = "copy"; }, 2000);
      });
    }
  });
})();
