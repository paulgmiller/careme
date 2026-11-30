// The list controls can be replaced by HTMX while the shopping page is open.
document.addEventListener("submit", async (event) => {
  const form = event.target;
  if (!form.matches("form[data-cart-transfer]")) return;
  event.preventDefault();

  // Open during the tap, then navigate the tab only after Careme returns a GET destination.
  const tab = window.open("", "_blank");
  const status = document.createElement("p");
  status.setAttribute("role", "status");
  status.textContent = "Opening your shopping destination…";
  if (tab) {
    tab.opener = null;
    tab.document.title = form.querySelector("button").textContent.trim();
    tab.document.body.append(status);
  } else {
    form.append(status);
  }

  try {
    const response = await window.fetch(form.action, {
      method: "POST",
      mode: "same-origin",
      redirect: "error",
      headers: { Prefer: "return=minimal" },
      body: new window.URLSearchParams(new window.FormData(form)),
    });
    const location = response.headers.get("Location");
    if (!response.ok || !location) throw new Error("Missing order destination");
    const destination = new URL(location, window.location.href).href;
    if (tab) {
      if (!tab.closed) tab.location.replace(destination);
    } else {
      // If automatic pop-ups are blocked, offer the returned URL on a normal link.
      const link = document.createElement("a");
      link.href = destination;
      link.target = "_blank";
      link.rel = "noopener noreferrer";
      link.textContent = "Continue to shopping";
      status.replaceChildren(link);
    }
  } catch {
    status.textContent = "Could not open your shopping destination. Try again from your Careme shopping list.";
  }
});
