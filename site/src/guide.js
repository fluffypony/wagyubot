import "/copy.js";

// The list of contents shows which section is being read: the last one whose heading
// has passed the upper part of the window.
const list = document.querySelector(".toc");
const links = new Map([...list.querySelectorAll("a")].map((a) => [document.querySelector(a.hash), a]));
let due = false, shown;
function mark() {
  due = false;
  const end = innerHeight + scrollY >= document.documentElement.scrollHeight - 2;
  const heads = [...links.keys()];
  const now = end ? heads.at(-1) : heads.findLast((h) => h.getBoundingClientRect().top < innerHeight / 3);
  if (now === shown) return;
  links.get(shown)?.removeAttribute("aria-current");
  shown = now;
  const a = links.get(now);
  if (!a) return;
  a.setAttribute("aria-current", "true");
  // In a low window the list scrolls in its own box.
  const box = list.getBoundingClientRect(), at = a.getBoundingClientRect();
  if (at.top < box.top || at.bottom > box.bottom) list.scrollTop += at.top - box.top - box.height / 2;
}
addEventListener("scroll", () => {
  if (due) return;
  due = true;
  requestAnimationFrame(mark);
}, { passive: true });
mark();
