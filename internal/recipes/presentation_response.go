package recipes

import (
	"bytes"
	"context"
	"html/template"
	"log/slog"
	"net/http"

	"careme/internal/httpx"
)

// renderHTML commits HTML only after the complete view renders successfully.
func renderHTML(ctx context.Context, w http.ResponseWriter, tmpl *template.Template, name string, view any) {
	var body bytes.Buffer
	if err := tmpl.ExecuteTemplate(&body, name, view); err != nil {
		httpx.InternalError(ctx, w, err, "failed to render HTML", "template", name)
		return
	}
	httpx.SetHTMLContentType(w)
	if _, err := body.WriteTo(w); err != nil {
		// The response is already committed; a second HTTP response cannot repair it.
		slog.ErrorContext(ctx, "write HTML response", "error", err)
	}
}
