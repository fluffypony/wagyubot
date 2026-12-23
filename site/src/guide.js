import "/copy.js";

// The list of contents shows which section is being read: the last one whose heading
// has passed the upper part of the window.
const links = new Map([...document.querySelectorAll(".toc a")].map((a) => [document.querySelector(a.hash), a]));
let due = false;
function mark() {
  due = false;
  const end = innerHeight + scrollY >= document.documentElement.scrollHeight - 2;
  const heads = [...links.keys()];
  const now = end ? heads.at(-1) : heads.findLast((h) => h.getBoundingClientRect().top < innerHeight / 3);
  for (const [h, a] of links) {
    if (h === now) a.setAttribute("aria-current", "true");
    else a.removeAttribute("aria-current");
  }
}
addEventListener("scroll", () => {
  if (due) return;
  due = true;
  requestAnimationFrame(mark);
}, { passive: true });
mark();
