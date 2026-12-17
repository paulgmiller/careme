(() => {
  const selector = 'input[name="hiddenMeal"]';
  const menu = () => document.getElementById("shopping-content");
  const key = () => `hiddenMeals:${menu().dataset.viewer}:${menu().dataset.list}`;
  let hidden = new Set();
  let activeKey;

  function update() {
    const controls = document.getElementById("shopping-finalize-controls");
    if (!controls) return;
    if (controls.dataset.viewer !== menu().dataset.viewer) {
      location.reload();
      return;
    }
    const count = menu().querySelectorAll(selector + ":checked").length;
    const empty = count === menu().querySelectorAll(".shopping-recipe-card").length;
    const built = controls.querySelectorAll("[data-built]");
    for (const section of built) section.hidden = count > 0;
    document.getElementById("shopping-build").hidden = built.length > 0 && !count;
    document.getElementById("finalizeButton").disabled = empty;
    document.getElementById("finalize-help").hidden = !empty;
  }

  function restore() {
    if (!menu()) return;
    if (activeKey !== key()) {
      activeKey = key();
      hidden.clear();
    }
    try {
      hidden = new Set(JSON.parse(sessionStorage.getItem(key()) || "[]"));
    } catch {
      // Keep changes in memory across polls if browser storage is disabled.
    }
    for (const box of menu().querySelectorAll(selector)) box.checked = hidden.has(box.value);
    update();
  }

  document.addEventListener("change", event => {
    if (!event.target.matches(selector)) return;
    hidden = new Set(Array.from(menu().querySelectorAll(selector + ":checked"), box => box.value));
    update();
    try {
      if (hidden.size) sessionStorage.setItem(key(), JSON.stringify([...hidden]));
      else sessionStorage.removeItem(key());
    } catch {
      // The checkboxes still submit with Build and Try again.
    }
  });
  document.addEventListener("htmx:afterSwap", restore);
  window.addEventListener("pageshow", restore);
  restore();
})();
