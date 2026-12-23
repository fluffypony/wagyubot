// The Copy buttons: each copies the text of the element that it names.
for (const b of document.querySelectorAll(".copy")) {
  b.addEventListener("click", async () => {
    const label = b.firstElementChild;
    const from = document.querySelector(b.dataset.copy);
    try {
      await navigator.clipboard.writeText(from.textContent);
      label.textContent = "Copied";
    } catch {
      getSelection().selectAllChildren(from);
      label.textContent = "Selected";
    }
    clearTimeout(b.timer);
    b.timer = setTimeout(() => (label.textContent = "Copy"), 1600);
  });
}
