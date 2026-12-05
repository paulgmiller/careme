(() => {
  const serverSignedIn = document.currentScript.dataset.serverSignedIn === "true";
  const errorMessage = document.getElementById("clerk-session-error");
  const pending = new WeakSet();
  let loading;

  async function loadClerk() {
    loading ??= window.Clerk.load().catch(error => {
      loading = undefined;
      throw error;
    });
    await loading;
    return window.Clerk;
  }

  // Clerk may restore the session after Go has rendered a signed-out page.
  loadClerk().then(clerk => {
    const key = `clerk-ssr-sync-reloaded:${window.location.pathname}${window.location.search}`;
    if (!serverSignedIn && clerk.isSignedIn && !window.sessionStorage.getItem(key)) {
      window.sessionStorage.setItem(key, "1");
      window.location.reload();
    }
  }).catch(error => console.warn("Could not check the initial session", error));

  // HTMX fires confirm for every request, including polls and newly swapped forms.
  document.addEventListener("htmx:confirm", async event => {
    event.preventDefault();
    const { elt, issueRequest } = event.detail;
    if (pending.has(elt)) return;
    pending.add(elt);
    try {
      const clerk = await loadClerk();
      if (clerk.isSignedIn && !await clerk.session.getToken()) {
        throw new Error("Clerk returned no session token");
      }
    } catch (error) {
      console.warn("Could not check the session before sending the request", error);
      errorMessage.hidden = false;
      return;
    } finally {
      pending.delete(elt);
    }
    errorMessage.hidden = true;
    if (elt.isConnected) issueRequest();
  });
})();
