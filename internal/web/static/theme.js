/* Site script. Loaded in <head> without defer, so the saved theme applies before first paint.
   External file on purpose: the site's Content-Security-Policy blocks inline scripts.
   1. Theme switch: system / dark / light, saved in localStorage. "system" removes the attribute
      so the CSS media query decides. Without JS the switch stays hidden (CSS) and the OS decides.
   2. Copy button on code blocks. */
(function () {
  var KEY = "uc-theme";
  var root = document.documentElement;
  root.classList.add("js");

  function get() { try { return localStorage.getItem(KEY) || "system"; } catch (e) { return "system"; } }
  function save(v) { try { v === "system" ? localStorage.removeItem(KEY) : localStorage.setItem(KEY, v); } catch (e) {} }
  function apply(v) {
    if (v === "system") root.removeAttribute("data-theme"); else root.setAttribute("data-theme", v);
    var btns = document.querySelectorAll("[data-theme-set]");
    for (var i = 0; i < btns.length; i++) btns[i].setAttribute("aria-pressed", String(btns[i].getAttribute("data-theme-set") === v));
  }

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
