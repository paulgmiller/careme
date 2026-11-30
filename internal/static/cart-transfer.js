// The POST stays on the shopping page. Only its GET destination opens in the new tab.
document.addEventListener("htmx:beforeSend", ({ target: form, detail: { xhr } }) => {
  if (!form.matches("form[data-cart-transfer]")) return;

  const ui = form.querySelector("template").content.cloneNode(true);
  const status = ui.querySelector("output");
  const link = ui.querySelector("a");
  const tab = window.open("", "_blank");
  if (tab) {
    tab.opener = null;
    tab.document.title = form.querySelector("button").textContent.trim();
  }
  (tab?.document.body ?? form).append(status);

  xhr.addEventListener("loadend", () => {
    const destination = xhr.getResponseHeader("Location");
    if (xhr.status !== 204 || !destination) {
      status.textContent = "Could not open your shopping destination. Try again from your Careme shopping list.";
      return;
    }
    link.href = new URL(destination, xhr.responseURL).href;
    status.replaceChildren(link);
    if (tab && !tab.closed) tab.location.replace(link.href);
  });
});
