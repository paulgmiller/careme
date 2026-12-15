package cache

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/stretchr/testify/require"
)

type busyBlobTransport struct {
	failures int
	attempts int
}

func (b *busyBlobTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	b.attempts++
	resp := &http.Response{Request: req, StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}
	if b.attempts <= b.failures {
		resp.StatusCode = http.StatusServiceUnavailable
		resp.Header.Set("x-ms-error-code", "ServerBusy")
	}
	return resp, nil
}

func TestBlobRetries(t *testing.T) {
	t.Setenv("AZURE_STORAGE_ACCOUNT_NAME", "example")
	t.Setenv("AZURE_STORAGE_PRIMARY_ACCOUNT_KEY", "dGVzdA==")
	for _, tc := range []struct {
		name               string
		properties         bool
		failures, attempts int
	}{
		{"read recovers on fifth retry", false, 5, 6},
		{"properties recover on fifth retry", true, 5, 6},
		{"read exhausts five retries", false, 6, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport := &busyBlobTransport{failures: tc.failures}
				blob, err := newBlobCache("recipes", transport)
				require.NoError(t, err)
				if tc.properties {
					_, err = blob.Exists(t.Context(), "grade")
				} else {
					var body io.ReadCloser
					body, err = blob.Get(t.Context(), "grade")
					if err == nil {
						require.NoError(t, body.Close())
					}
				}
				if tc.attempts <= tc.failures {
					require.True(t, bloberror.HasCode(err, bloberror.ServerBusy), "%v", err)
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, tc.attempts, transport.attempts)
			})
		})
	}
}
