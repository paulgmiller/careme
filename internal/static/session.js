(() => {
  const serverSignedIn = document.currentScript.dataset.serverSignedIn === "true";
  const prompt = document.getElementById("clerk-session-error");
  const message = document.getElementById("session-message");
  const signIn = document.getElementById("session-sign-in");
  const retry = document.getElementById("session-retry");
  const question = document.getElementById("question");
  const draftKey = "careme-question:" + window.location.pathname;
  const pending = new WeakSet();
  // A boosted navigation replaces the page contents within the same document.
  const listeners = new window.AbortController();
  const { signal } = listeners;
  prompt.addEventListener("htmx:beforeCleanupElement", () => listeners.abort());
  let loading;
  let retryRequest;

  // A history snapshot can include the transient prompt from the previous visit.
  prompt.hidden = true;

  function saveDraft(event) {
    try {
      if (question?.value) window.sessionStorage.setItem(draftKey, question.value);
      return true;
    } catch {
      event.preventDefault();
      message.textContent = "Your browser couldn’t save your question. Copy it and clear the field to continue.";
      return false;
    }
  }

  if (question) {
    try {
      const draft = window.sessionStorage.getItem(draftKey);
      if (draft !== null) {
        question.value = draft;
        window.sessionStorage.removeItem(draftKey);
      }
    } catch (error) {
      console.warn("Could not restore the question draft", error);
    }
  }

  signIn.addEventListener("click", saveDraft);
  retry.addEventListener("click", event => {
    if (!window.Clerk) {
      if (saveDraft(event)) window.location.reload();
      return;
    }
    prompt.hidden = true;
    retryRequest();
  });

  function showSignIn() {
    const { pathname, search, hash } = window.location;
    const destination = window.btoa(pathname + search + hash)
      .replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
    signIn.href = "/sign-in?return_to_b64=" + destination;
    signIn.hidden = false;
    retry.hidden = true;
    message.textContent = "Sign in again to continue.";
    prompt.hidden = false;
  }

  async function loadClerk() {
    loading ??= window.Clerk.load().catch(error => {
      loading = undefined;
      throw error;
    });
    await loading;
    return window.Clerk;
  }

  // Clerk can restore a session after Go has rendered the public guest page.
  if (!serverSignedIn) {
    loadClerk().then(async clerk => {
      const key = "clerk-ssr-sync-reloaded:" + window.location.pathname + window.location.search;
      if (clerk.isSignedIn && !window.sessionStorage.getItem(key) && await clerk.session.getToken() && !signal.aborted) {
        window.sessionStorage.setItem(key, "1");
        window.location.reload();
      }
    }).catch(error => console.warn("Could not check the initial session", error));
  } else {
    // Start loading now so a user action usually finds Clerk ready.
    loadClerk().catch(() => {});
  }

  document.addEventListener("htmx:configRequest", event => {
    if (serverSignedIn) event.detail.headers["Careme-Session"] = "required";
  }, { signal });

  document.addEventListener("htmx:responseError", event => {
    const xhr = event.detail.xhr;
    if (xhr.status === 401 && xhr.getResponseHeader("Careme-Session") === "sign-in") {
      event.stopPropagation();
      showSignIn();
    }
  }, { capture: true, signal });

  // A load-triggered poll and an explicit submit take the same path. Reissue
  // only after checking the token, while the originating element is still live.
  document.addEventListener("htmx:confirm", event => {
    if (!serverSignedIn && prompt.hidden) return;
    event.preventDefault();
    const { elt, issueRequest } = event.detail;
    if (pending.has(elt) || !prompt.hidden) return;

    async function sendWhenReady() {
      pending.add(elt);
      try {
        const clerk = await loadClerk();
        if (!clerk.isSignedIn || !await clerk.session.getToken()) {
          showSignIn();
          return;
        }
      } catch (error) {
        console.warn("Could not check the session before sending the request", error);
        if (prompt.hidden) {
          retryRequest = sendWhenReady;
          signIn.hidden = true;
          retry.hidden = false;
          message.textContent = "Couldn’t check your sign-in.";
          prompt.hidden = false;
        }
        return;
      } finally {
        pending.delete(elt);
      }
      if (elt.isConnected && prompt.hidden) issueRequest();
    }

    sendWhenReady();
  }, { signal });
})();
