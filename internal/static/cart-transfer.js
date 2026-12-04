// Reserve the tab during the tap. Only the retailer's GET destination crosses tabs.
document.addEventListener("htmx:beforeSend", ({ target: form, detail: { xhr } }) => {
  if (!form.matches("form[data-cart-transfer]")) return;

  const tab = window.open("", "_blank");
  let status = form.querySelector("output");
  status.textContent = "";
  if (tab) {
    tab.opener = null;
    tab.document.title = "Preparing your cart";
    const viewport = tab.document.createElement("meta");
    viewport.name = "viewport";
    viewport.content = "width=device-width, initial-scale=1";
    tab.document.head.append(viewport);
    tab.document.body.style.cssText = "margin: 2rem; font: 1.125rem system-ui, sans-serif";
    status = tab.document.body.appendChild(tab.document.createElement("output"));
  }
  status.textContent = "Preparing your cart…";

  xhr.addEventListener("loadend", () => {
    const location = xhr.getResponseHeader("Location");
    if (xhr.status !== 204 || !location) {
      status.textContent = "Could not open your cart. Try again from your shopping list.";
      return;
    }
    const destination = new URL(location, xhr.responseURL);
    if (!tab) window.location.assign(destination);
    else if (!tab.closed) tab.location.replace(destination);
  });
});
