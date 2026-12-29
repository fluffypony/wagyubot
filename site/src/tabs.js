// The install command: one tab for each system. The last command of a page, if it has
// one without tabs, shows the one of this system.
const tabs = [...document.querySelectorAll(".tabs button")];
function choose(tab, focus) {
  for (const t of tabs) {
    t.setAttribute("aria-selected", t === tab);
    t.tabIndex = t === tab ? 0 : -1;
  }
  document.querySelector("#cmd").setAttribute("aria-labelledby", tab.id);
  document.querySelector("#cmd-text").textContent = tab.dataset.cmd;
  if (focus) tab.focus();
}
for (const [i, t] of tabs.entries()) {
  t.addEventListener("click", () => choose(t));
  t.addEventListener("keydown", (e) => {
    const step = { ArrowRight: 1, ArrowLeft: -1 }[e.key];
    if (step) choose(tabs[(i + step + tabs.length) % tabs.length], true);
  });
}
if (/Windows/.test(navigator.userAgent)) {
  const windows = document.querySelector("#tab-win");
  choose(windows);
  const last = document.querySelector("#cmd-last");
  if (last) last.textContent = windows.dataset.cmd;
}
