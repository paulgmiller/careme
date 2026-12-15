// Open a fresh form outside the card so progress polling preserves the editor.
document.addEventListener("click", (event) => {
  const button = event.target.closest("[data-replacement-form]");
  if (!button) return;

  const dialog = document.getElementById("meal-replacement");
  const template = document.getElementById(button.dataset.replacementForm);
  dialog.replaceChildren(template.content.cloneNode(true));
  dialog.showModal();
});
