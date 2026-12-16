function updateRegenerateButton() {
  const note = document.getElementById("instructions");
  if (!note) return;

  const hiddenMeal = document.querySelector("#shopping-content [data-dismissed]");
  note.form.querySelector("button[type=submit]").disabled = !note.value.trim() && !hiddenMeal;
}

document.addEventListener("input", updateRegenerateButton);
document.addEventListener("htmx:afterSwap", updateRegenerateButton);
updateRegenerateButton();
