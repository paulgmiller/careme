// Package orders handles navigation from shopping-list transfers.
package orders

import "net/http"

// Redirect lets the shopping page navigate its new tab to the same destination
// that a native browser form or OAuth callback follows directly.
func Redirect(w http.ResponseWriter, r *http.Request, destination string) {
	if r.Method == http.MethodPost && r.Header.Get("Prefer") == "return=minimal" {
		w.Header().Set("Location", destination)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, destination, http.StatusSeeOther)
}
