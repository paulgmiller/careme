# Clerk authentication and session recovery

Careme verifies the Clerk token in the `__session` cookie on each application request. An expired token can belong to a browser session that Clerk can still renew. Verification failure leaves the request without Clerk claims and preserves the browser cookies. This also prevents a late response from erasing a token renewed by another request. Explicit logout revokes the active Clerk session when its ID is available and expires the app-domain Clerk cookies.

## What happens when a session expires

| Request | What the shopper sees |
| --- | --- |
| Visit a public recipe | The page opens as a guest. If Clerk restores the session, the browser can reload once to show the signed-in view. |
| Visit a page that requires sign-in | Careme responds with HTTP 303 to sign-in. After sign-in, the browser opens a local page with GET. |
| Submit an HTMX form or poll from a signed-in page | The browser waits for Clerk to obtain a token. If the session has ended, a shared prompt offers same-tab sign-in and pauses further HTMX requests. A temporary failure checking Clerk offers **Try again**. |
| Sign in while asking a recipe question | Clicking **Sign in** saves the question in tab-scoped session storage. Returning to that recipe restores the text for the shopper to review and submit. |
| Start a Kroger or Instacart transfer | The native form redirects through sign-in to the shopping list. The shopper clicks the cart button again. For expiry during Kroger account linking, see [Kroger transfer flow](ordering.md#transfer-flow). |

## Adding a page or handler

Render the shared `clerk_refresh.html` template with `ServerSignedIn` set from the current request. The shared script handles HTMX submissions and background polls. On signed-in pages it adds `Careme-Session: required`. If the server has no verified claims, middleware stops the request before the handler runs and returns HTTP 401 with `Careme-Session: sign-in`. This prevents a signed-in action from writing guest data. Guest pages can still use routes that support guests.

The header expresses the page’s expectation. Each protected handler must still check the verified identity and enforce its authorization rules, including when the header is absent. For browser interactions requiring login, use `auth.SignInRequired`. It returns the shared HTMX response or a 303 for native navigation. A native POST returns through its local referring page, with `/` as the fallback. The recipe question and cart flows both require an explicit submission after sign-in.

Careme’s `/sign-in` and `/sign-up` routes carry the local destination in `return_to_b64` (unpadded URL-safe base64). The hosted Clerk flow returns through `/auth/establish`, which loads Clerk on Careme’s origin before navigating to the destination. Configure `CLERK_SECRET_KEY` for server verification, `CLERK_PUBLISHABLE_KEY` for the browser, and `CLERK_DOMAIN` for hosted sign-in. `PUBLIC_ORIGIN` selects the public origin for the return to Careme.

The [server middleware](../internal/auth/clerk.go) and [browser script](../internal/static/session.js) implement this contract. The [middleware tests](../internal/auth/clerk_test.go) cover missing, expired, and valid tokens. The [browser tests](../cmd/careme/web_e2e_test.go) exercise renewal during polling and same-tab question recovery.
