package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	stdhtml "html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"careme/internal/ai"
	"careme/internal/auth"
	"careme/internal/cache"
	"careme/internal/campaigns"
	"careme/internal/config"
	"careme/internal/farmersmarket"
	"careme/internal/httpx"
	"careme/internal/locations"
	"careme/internal/logsetup"
	ordertypes "careme/internal/orders/types"
	"careme/internal/providerregistry"
	"careme/internal/recipes"
	"careme/internal/recipes/critique"
	"careme/internal/recipes/status"
	"careme/internal/routing"
	"careme/internal/static"
	"careme/internal/templates"
	"careme/internal/users"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"
)

type fakeProduceScorer struct{}

type cartTestShoppingMerger struct{}

func (cartTestShoppingMerger) MergeShoppingQuantities(_ context.Context, ingredients []ai.Ingredient, _ []ai.InputIngredient) ([]ai.ShoppingItem, error) {
	// The mock recipes contain pantry ingredients only. Include a matched product
	// explicitly so this end-to-end test exercises the native cart form too.
	items := []ai.ShoppingItem{{ProductID: "test-groceries", Name: "Test groceries", Buy: new(float64(1))}}
	for _, ingredient := range ingredients {
		items = append(items, ai.ShoppingItem{Name: ingredient.Name, Needed: ingredient.Quantity})
	}
	return items, nil
}

func (fakeProduceScorer) ProduceScore(_ context.Context, loc locations.Location) *int {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(loc.ID))
	score := int(hash.Sum32()%99) + 1
	return &score
}

func TestWebEndToEndFlowWithMocks(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()

	client := newTestClient(t)
	resp := mustGet(t, client, srv.URL+"/ready") // our readiness probe works even with mocks?
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected /ready to return 200 OK, got %d", resp.StatusCode)
	}

	// Step 1: query locations for 90005 and find a recipe-generation form.
	locationsBody := mustGetBody(t, client, srv.URL+"/locations?zip=90005")
	locationID := extractLocationID(t, locationsBody)

	// Step 2: start generation with POST and follow its GET status page until recipes render.
	initialRecipesURL := mustStartRecipeGeneration(t, client, srv.URL+"/recipes", url.Values{
		"location": {locationID},
	})
	_, recipesBody := followUntilRecipes(t, client, initialRecipesURL, true /*expectProgress*/)

	// Step 3: select one recipe to save and two to dismiss.
	recipesHash := extractRecipesHash(t, recipesBody)
	recipeHashes := extractRecipeHashes(t, recipesBody)
	if len(recipeHashes) < 3 {
		t.Fatalf("expected at least 3 recipes, got %d", len(recipeHashes))
	}

	savedHash := recipeHashes[0]
	// Step 2b: load a shared recipe page directly.
	_ = mustGetBody(t, client, srv.URL+"/recipe/"+url.PathEscape(savedHash))
	dismissedHashes := recipeHashes[1:3]

	// Step 4: persist selection immediately via HTMX.
	saveURL := srv.URL + "/recipe/" + url.PathEscape(savedHash) + "/save"
	_ = mustPostFormBodyHTMX(t, client, saveURL, url.Values{"h": {recipesHash}})
	for _, dismissed := range dismissedHashes {
		dismissURL := srv.URL + "/recipe/" + url.PathEscape(dismissed) + "/dismiss"
		_ = mustPostFormBodyHTMX(t, client, dismissURL, url.Values{"h": {recipesHash}})
	}

	// Step 5: finalize using server-side selection.
	finalizeURL := srv.URL + "/recipes/" + url.PathEscape(recipesHash) + "/finalize"
	finalizeRedirect := mustPostFormRedirectHTMX(t, client, finalizeURL, url.Values{})
	if !strings.HasPrefix(finalizeRedirect, "/recipes?") {
		t.Fatalf("expected finalize redirect to /recipes, got %q", finalizeRedirect)
	}
	_, finalizedBody := followUntilRecipes(t, client, srv.URL+finalizeRedirect, false /*expectProgress*/)
	recipeHashes = extractRecipeHashes(t, finalizedBody)
	if len(recipeHashes) != 1 {
		t.Fatalf("expected finalized page to show 1 recipe, got %d", len(recipeHashes))
	}
	if recipeHashes[0] != savedHash {
		t.Fatalf("expected finalized recipe to be %s, got %s", savedHash, recipeHashes[0])
	}
	savedTitle := extractRecipeTitleForHash(t, finalizedBody, savedHash)
	for _, dismissed := range dismissedHashes {
		if recipeHashes[0] == dismissed {
			t.Fatalf("finalized recipe %s was in dismissed list", dismissed)
		}
	}

	// Submit the native form and follow the redirect to the mock cart.
	form := url.Values{
		"idempotency_key":  {stdhtml.UnescapeString(extractHiddenValue(t, finalizedBody, "idempotency_key"))},
		"transfer_request": {stdhtml.UnescapeString(extractHiddenValue(t, finalizedBody, "transfer_request"))},
	}
	postCart := func() ordertypes.Transfer {
		t.Helper()
		response, err := client.PostForm(srv.URL+"/mock/order-transfers", form)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("mock cart returned %d", response.StatusCode)
		}
		var result ordertypes.Transfer
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	transfer := postCart()
	transferredBody := mustGetBody(t, client, srv.URL+finalizeRedirect)
	if !strings.Contains(transferredBody, "Review cart") || strings.Contains(transferredBody, `name="transfer_request"`) {
		t.Fatalf("expected saved cart link to replace transfer form: %s", transferredBody)
	}
	var input ordertypes.TransferRequest
	if err := json.Unmarshal([]byte(form.Get("transfer_request")), &input); err != nil {
		t.Fatal(err)
	}
	if transfer.Status != ordertypes.TransferApplied || len(transfer.Items) != len(input.Items) {
		t.Fatalf("unexpected mock cart: %+v", transfer)
	}
	for i, item := range transfer.Items {
		if item.ProductID != input.Items[i].ProductID || item.AcceptedQuantity != 1 || item.RejectedQuantity != 0 {
			t.Fatalf("unexpected mock item result: %+v", item)
		}
	}
	// Reposting the native form reuses its result.
	repeated := postCart()
	if !reflect.DeepEqual(transfer, repeated) {
		t.Fatalf("duplicate submission changed mock cart: %+v", repeated)
	}

	// Step 6: ask a question on the finalized single recipe page.
	question := "Can I use skirt steak instead?"
	responseID := extractHiddenValue(t, mustGetBody(t, client, srv.URL+"/recipe/"+url.PathEscape(savedHash)), "response_id")
	questionURL := srv.URL + "/recipe/" + url.PathEscape(savedHash) + "/question"
	questionBody := mustPostFormBodyHTMX(t, client, questionURL, url.Values{
		"response_id":  {responseID},
		"question":     {question},
		"recipe_title": {savedTitle},
	})
	if !strings.Contains(questionBody, question) {
		t.Fatalf("expected question thread to include question %q", question)
	}
	expectedPrompt := "Regarding " + savedTitle + ": " + question
	if !strings.Contains(questionBody, "Mock answer: "+expectedPrompt) {
		t.Fatalf("expected question thread to include mock answer for %q", expectedPrompt)
	}

	// Step 7: submit cooked feedback and ensure it persists on the recipe page.
	feedbackURL := srv.URL + "/recipe/" + url.PathEscape(savedHash) + "/feedback"
	feedbackComment := "Turned out great. Next time add more lime."
	feedbackBody := mustPostFormBodyHTMX(t, client, feedbackURL, url.Values{
		"cooked":   {"true"},
		"stars":    {"4"},
		"feedback": {feedbackComment},
	})
	if !strings.Contains(feedbackBody, "Saved") {
		t.Fatalf("expected feedback response to include saved confirmation, got: %s", feedbackBody)
	}

	recipeBody := mustGetBody(t, client, srv.URL+"/recipe/"+url.PathEscape(savedHash))
	if !strings.Contains(recipeBody, feedbackComment) {
		t.Fatalf("expected recipe page to contain saved feedback comment %q", feedbackComment)
	}
	if !strings.Contains(recipeBody, `data-initial-stars="4"`) {
		t.Fatalf("expected recipe page to persist stars value, got body: %s", recipeBody)
	}

	// Step 8: change cooking preferences, then regenerate from the finalized page.
	// The redirect must use the same hash as the generation started with those preferences.
	_ = mustPostFormBody(t, client, srv.URL+"/user", url.Values{
		"directive": {"No shellfish"},
	})
	finalizedBody = mustGetBody(t, client, srv.URL+finalizeRedirect)
	regenerateHash := extractRecipesHash(t, finalizedBody)
	regenerateURL := srv.URL + "/recipes/" + url.PathEscape(regenerateHash) + "/regenerate"
	regenerateRedirect := mustPostFormRedirectHTMX(t, client, regenerateURL, url.Values{
		"instructions": {"make it vegetarian"},
	})
	redirectURL, err := url.Parse(regenerateRedirect)
	if err != nil {
		t.Fatalf("invalid regeneration redirect %q: %v", regenerateRedirect, err)
	}
	newHash := redirectURL.Query().Get("h")
	if newHash == "" || newHash == regenerateHash {
		t.Fatalf("expected regeneration redirect with a new hash, got %q", regenerateRedirect)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		body := mustGetBody(t, client, srv.URL+regenerateRedirect)
		if strings.Contains(body, "Recipe generation did not start.") {
			t.Fatalf("regeneration redirect %q has no generation status", regenerateRedirect)
		}
		if strings.Contains(body, `/recipes/`+newHash+`/regenerate`) {
			if len(extractRecipeHashes(t, body)) < 2 {
				t.Fatal("expected regenerated recipes alongside the saved recipe")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for regenerated recipes at %q", regenerateRedirect)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type browserSessionAuth struct {
	auth.AuthClient
	signedIn bool
}

func (a browserSessionAuth) GetUserIDFromRequest(r *http.Request) (string, bool) {
	if !a.signedIn {
		return "", false
	}
	if httpx.IsHTMX(r) {
		cookie, err := r.Cookie("test-session")
		if err != nil || cookie.Value != "fresh" {
			return "", false
		}
	}
	return a.AuthClient.GetUserIDFromRequest(r)
}

func (a browserSessionAuth) WithAuthHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, ok := a.GetUserIDFromRequest(r); ok {
			r = r.WithContext(logsetup.WithUserID(r.Context(), user))
		}
		next.ServeHTTP(w, r)
	})
}

func TestShoppingPollRecoversSession(t *testing.T) {
	chrome, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("browser regression test requires Google Chrome")
	}
	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	cfg.Clerk.PublishableKey = "pk_test_shopping"
	t.Cleanup(func() { require.NoError(t, templates.Init(&config.Config{})) })

	for _, tc := range []struct {
		name           string
		signedIn       bool
		cookieDelayMS  int
		sessionEnded   bool
		completeOnPoll int32
		wantPolls      int32
		wantHide       bool
	}{
		{name: "poll waits for renewed token", signedIn: true, cookieDelayMS: 1500, completeOnPoll: 1, wantPolls: 1, wantHide: true},
		{name: "signed in during progress", signedIn: true, completeOnPoll: 2, wantPolls: 2, wantHide: true},
		{name: "guest", completeOnPoll: 1, wantPolls: 1},
		{name: "expired session pauses polling", signedIn: true, sessionEnded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := recipes.DefaultParams(&locations.Location{ID: "70000123", Name: "Test Store"}, time.Now())
			var pages, polls atomic.Int32
			store := cache.NewInMemoryCache()
			mockAuth := browserSessionAuth{AuthClient: auth.Mock(cfg), signedIn: tc.signedIn}
			mux := newTestWebMux(t, cfg, store, mockAuth)
			recipeStore := recipes.IO(store)
			hash := params.Hash()
			recipe := ai.Recipe{Title: "Braised beans", Instructions: []string{"Simmer the beans."}, OriginHash: hash}
			require.NoError(t, recipeStore.SaveParams(t.Context(), params))
			require.NoError(t, recipeStore.SaveRecipe(t.Context(), recipe))
			generation := status.NewStore(store)
			require.NoError(t, generation.Start(t.Context(), hash, status.InitialMessage))
			require.NoError(t, generation.Plan(t.Context(), hash, []ai.RecipePlan{{DishFormat: "stew"}}))

			mux.HandleFunc("/test-clerk/", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/javascript")
				_, err := fmt.Fprintf(w, `window.Clerk = { isSignedIn: %t, load: async () => {} };
				if (Clerk.isSignedIn) {
					const renewal = new Promise(resolve => setTimeout(() => {
						document.cookie = "test-session=fresh; path=/";
						resolve("renewed");
					}, %d));
					Clerk.session = {getToken: () => %t ? null : renewal};
				}

				// Capture the buttons Chrome actually shows together on this recipe after each swap.
				document.addEventListener("htmx:afterSettle", () => {
					const card = document.querySelector('article:has(a[href="/recipe/%s"])');
					if (!card) return;
					card.dataset.visibleButtons = [...card.querySelectorAll("button")]
						.filter(button => button.checkVisibility({ opacityProperty: true, visibilityProperty: true }))
						.map(button => button.innerText.trim()).join(",");
				});`, tc.signedIn, tc.cookieDelayMS, tc.sessionEnded, recipe.ComputeHash())
				assert.NoError(t, err)
			})
			handler := rootMiddleware(mockAuth, mux)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/recipes" {
					handler.ServeHTTP(w, r)
					return
				}
				if httpx.IsHTMX(r) {
					if tc.signedIn {
						assert.Equal(t, "required", r.Header.Get("Careme-Session"))
						cookie, err := r.Cookie("test-session")
						if assert.NoError(t, err) {
							assert.Equal(t, "fresh", cookie.Value)
						}
					} else {
						assert.Empty(t, r.Header.Get("Careme-Session"))
					}
					// Publish completion on a specific poll so the browser sees the same sequence on slow CI runners.
					poll := polls.Add(1)
					switch {
					case poll < tc.completeOnPoll:
						assert.NoError(t, generation.RecipeReady(r.Context(), hash, 0, recipe.ComputeHash()))
					case poll == tc.completeOnPoll:
						err := recipeStore.SaveShoppingList(r.Context(), &ai.ShoppingList{Recipes: []ai.Recipe{recipe}}, hash)
						assert.NoError(t, err)
					}
					handler.ServeHTTP(w, r)
					return
				}
				pages.Add(1)
				serveWithTestClerk(t, w, r, handler)
			}))
			t.Cleanup(srv.Close)

			// Allow for cold Chrome startup on CI before the page's virtual clock starts.
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			dom, err := exec.CommandContext(ctx, chrome, "--headless", "--no-sandbox", "--disable-gpu",
				"--user-data-dir="+t.TempDir(), "--dump-dom", "--virtual-time-budget=5000",
				srv.URL+"/recipes?h="+hash).Output()
			require.NoError(t, err, "Chrome dump-dom (context: %v, pages: %d, polls: %d)", ctx.Err(), pages.Load(), polls.Load())
			assert.EqualValues(t, 1, pages.Load(), "recovery must preserve the open document")
			assert.Equal(t, tc.wantPolls, polls.Load())
			if tc.sessionEnded {
				assert.Regexp(t, `<div id="clerk-session-error"[^>]*>`, string(dom))
				assert.Contains(t, string(dom), "Sign in again to continue.")
				return
			}
			assert.Contains(t, string(dom), `hx-post="/recipe/`+recipe.ComputeHash()+`/save"`)
			assert.Equal(t, tc.wantHide, strings.Contains(string(dom), `hx-post="/recipe/`+recipe.ComputeHash()+`/dismiss"`))
			match := regexp.MustCompile(`data-visible-buttons="([^"]*)"`).FindStringSubmatch(string(dom))
			require.Len(t, match, 2, "expected the browser to observe the loaded recipe card")
			visibleButtons := strings.Split(match[1], ",")
			if tc.wantHide {
				assert.Subset(t, visibleButtons, []string{"Add", "Hide", "Details"})
			} else {
				assert.Subset(t, visibleButtons, []string{"Add", "Details"})
				assert.NotContains(t, visibleButtons, "Hide")
			}
		})
	}
}

// Point the rendered page's pinned Clerk script at the browser test double.
func serveWithTestClerk(t *testing.T, w http.ResponseWriter, r *http.Request, handler http.Handler) {
	t.Helper()
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, r)
	maps.Copy(w.Header(), page.Header())
	w.WriteHeader(page.Code)
	_, err := fmt.Fprint(w, strings.Replace(page.Body.String(), "https://cdn.jsdelivr.net/npm/@clerk/", "/test-clerk/", 1))
	assert.NoError(t, err)
}

func TestExpiredQuestionSessionRestoresDraft(t *testing.T) {
	chrome, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("browser regression test requires Google Chrome")
	}
	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	cfg.Clerk.PublishableKey = "pk_test_recipe"
	t.Cleanup(func() { require.NoError(t, templates.Init(&config.Config{})) })
	for _, serverRejects := range []bool{false, true} {
		t.Run(fmt.Sprintf("serverRejects=%t", serverRejects), func(t *testing.T) {
			store := cache.NewInMemoryCache()
			mockAuth := browserSessionAuth{AuthClient: auth.Mock(cfg), signedIn: true}
			mux := newTestWebMux(t, cfg, store, mockAuth)
			params := recipes.DefaultParams(&locations.Location{ID: "70000123", Name: "Test Store"}, time.Now())
			recipe := ai.Recipe{Title: "Braised beans", OriginHash: params.Hash()}
			require.NoError(t, recipes.IO(store).SaveParams(t.Context(), params))
			require.NoError(t, recipes.IO(store).SaveRecipe(t.Context(), recipe))
			recipePath := "/recipe/" + recipe.ComputeHash()
			returnTo := recipePath + "?from=menu"

			mux.HandleFunc("/test-clerk/", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/javascript")
				_, err := fmt.Fprintf(w, `let attempts = 0;
				window.Clerk = {isSignedIn: true, load: async () => {}, session: {getToken: async () => {
					if (document.cookie.includes("test-session=fresh")) return "fresh";
					if (++attempts === 1) throw Error("offline");
					return %t ? "stale" : null;
				}}};`, serverRejects)
				assert.NoError(t, err)
			})
			var signIns, rejected, submitted atomic.Int32
			mux.HandleFunc("GET /sign-in", func(w http.ResponseWriter, r *http.Request) {
				signIns.Add(1)
				target, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("return_to_b64"))
				assert.NoError(t, err)
				assert.Equal(t, returnTo, string(target))
				http.SetCookie(w, &http.Cookie{Name: "test-session", Value: "fresh", Path: "/"})
				http.Redirect(w, r, returnTo, http.StatusSeeOther)
			})
			mux.HandleFunc("GET /test-question", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, err := fmt.Fprintf(w, `<body><iframe src="%s"></iframe><script>
				const frame = document.querySelector("iframe");
				frame.addEventListener("load", () => {
					const page = frame.contentDocument;
					const question = page.getElementById("question");
					if (!question) return;
					if (document.cookie.includes("test-session=fresh")) {
						document.body.dataset.restored = question.value;
						question.form.requestSubmit();
						return;
					}
					const retry = page.getElementById("session-retry");
					const signIn = page.getElementById("session-sign-in");
					let retried = false;
					const observer = new MutationObserver(() => {
						if (!retried && retry.checkVisibility()) {
							retried = true;
							document.body.dataset.beforeRetry = question.value;
							retry.click();
						} else if (signIn.checkVisibility()) {
							observer.disconnect();
							document.body.dataset.beforeSignIn = question.value;
							signIn.click();
						}
					});
					observer.observe(page.getElementById("clerk-session-error"), {attributes:true, subtree:true, childList:true});
					question.value = "More garlic?";
					question.form.requestSubmit();
				});
				</script></body>`, returnTo)
				assert.NoError(t, err)
			})
			handler := rootMiddleware(mockAuth, mux)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case recipePath:
					serveWithTestClerk(t, w, r, handler)
					return
				case recipePath + "/question":
					assert.Equal(t, "required", r.Header.Get("Careme-Session"))
					cookie, err := r.Cookie("test-session")
					if err != nil || cookie.Value != "fresh" {
						rejected.Add(1)
						w.Header().Set("Careme-Session", "sign-in")
						http.Error(w, "sign in", http.StatusUnauthorized)
						return
					}
					assert.Equal(t, "More garlic?", r.FormValue("question"))
					submitted.Add(1)
				}
				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			dom, err := exec.CommandContext(ctx, chrome, "--headless", "--no-sandbox", "--disable-gpu",
				"--user-data-dir="+t.TempDir(), "--dump-dom", "--virtual-time-budget=5000", srv.URL+"/test-question").Output()
			require.NoError(t, err)
			assert.Contains(t, string(dom), `data-before-retry="More garlic?"`)
			assert.Contains(t, string(dom), `data-before-sign-in="More garlic?"`)
			assert.Contains(t, string(dom), `data-restored="More garlic?"`)
			assert.EqualValues(t, 1, signIns.Load())
			assert.EqualValues(t, 1, submitted.Load())
			if serverRejects {
				assert.EqualValues(t, 1, rejected.Load())
			} else {
				assert.Zero(t, rejected.Load())
			}
		})
	}
}

func TestHomeShowsFavoriteStoreChefNotesEvenWhenNameLookupFails(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()

	client := newTestClient(t)
	_ = mustPostFormBody(t, client, srv.URL+"/user", url.Values{
		"favorite_store": {"70500874"},
	})

	body := mustGetBody(t, client, srv.URL+"/")
	if !strings.Contains(body, "Favorite store") {
		t.Fatalf("expected favorite store card on home page, got body: %s", body)
	}
	if !strings.Contains(body, `method="POST" action="/recipes"`) ||
		!strings.Contains(body, `name="location" value="70500874"`) {
		t.Fatalf("expected home page recipe form for favorite store, got body: %s", body)
	}
	if !strings.Contains(body, "Chef notes") {
		t.Fatalf("expected chef notes toggle on home page, got body: %s", body)
	}
	if !strings.Contains(body, `name="instructions"`) {
		t.Fatalf("expected home page chef notes form, got body: %s", body)
	}
}

func TestHomeRoutesAreExplicit(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()

	client := newTestClient(t)

	for _, path := range []string{"/", "/index.html", "/index.htm"} {
		resp := mustGet(t, client, srv.URL+path)
		body := readAll(t, resp.Body)
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d: %s", path, resp.StatusCode, body)
		}
		requireValidHTML(t, path, resp.Header.Get("Content-Type"), body)
	}

	resp := mustGet(t, client, srv.URL+"/foobar")
	body := readAll(t, resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("failed to close response body: %v", err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /foobar expected 404, got %d: %s", resp.StatusCode, body)
	}
}

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()

	cfg := &config.Config{Mocks: config.MockConfig{Enable: true}}
	mockAuth := auth.Mock(cfg)
	return httptest.NewServer(rootMiddleware(mockAuth, newTestWebMux(t, cfg, cache.NewInMemoryCache(), mockAuth)))
}

func newTestWebMux(t *testing.T, cfg *config.Config, cacheStore cache.ListCache, mockAuth auth.AuthClient) *http.ServeMux {
	t.Helper()
	err := templates.Init(cfg) // initialize templates so they don't hit the file system during tests
	if err != nil {
		t.Fatalf("failed to create templates %v", err)
	}

	userStorage := users.NewStorage(cacheStore)
	postJobs := recipes.PostRecipeJobs{recipes.NewRecipeImageGenerator(recipes.NewImageStore(cacheStore), recipes.NewMockImageGen()), recipes.NewMockWineGenerator(cacheStore)}

	backgroundJobs := postJobs.Background()
	t.Cleanup(backgroundJobs.Wait)
	generator := recipes.NewMockGenerator(recipes.IO(cacheStore), critique.NewMock(cacheStore), status.NewStore(cacheStore), backgroundJobs)
	centroids := locations.LoadCentroids()
	locationBackends, err := providerregistry.NewFactory(cfg).NewLocationBackends(centroids)
	if err != nil {
		t.Fatalf("failed to create location server: %v", err)
	}
	locationStorage, err := locations.New(cacheStore, centroids, locationBackends)
	if err != nil {
		t.Fatalf("failed to create location server: %v", err)
	}

	rootMux := http.NewServeMux()
	appRoutes := routing.Wrap(rootMux, updateSessionCookie)
	infraRoutes := rootMux
	static.Register(infraRoutes)
	locationServer := locations.NewServer(locationStorage, centroids, userStorage, fakeProduceScorer{})
	locationServer.Register(appRoutes, mockAuth)
	utfactory := users.FakeUnsubscribeTokenFactory()
	users.NewHandler(userStorage, locationStorage, mockAuth, utfactory, "http://example.com").Register(appRoutes)
	recipeHandler, err := recipes.NewHandler(cfg, userStorage, generator, locationStorage, cacheStore, recipes.NewImageStore(cacheStore), recipes.NewMockImageGen(), mockAuth, cartTestShoppingMerger{}, providerregistry.NewFactory(cfg).NewOrderViewBuilder(cacheStore))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(recipeHandler.Wait)
	recipeHandler.Register(appRoutes)
	if err := providerregistry.NewFactory(cfg).RegisterOrders(appRoutes, providerregistry.OrderOptions{Cache: cacheStore, Auth: mockAuth}); err != nil {
		t.Fatal(err)
	}
	farmersMarketStore := farmersmarket.NewStore(cacheStore)
	farmersMarketUploader := farmersmarket.NewUploader(farmersMarketStore)
	farmersmarket.NewHandler(farmersMarketUploader, cacheStore, mockAuth, farmersmarket.MockExtractor{}).Register(appRoutes)
	campaigns.Register(appRoutes, userStorage, mockAuth)
	home{userStorage, locationStorage, mockAuth}.register(appRoutes)

	ro := &readyOnce{}
	ro.add(locationServer)

	infraRoutes.Handle("/ready", ro)

	return rootMux
}

func newTestClient(t *testing.T) *http.Client {
	return &http.Client{}
}

func mustGet(t *testing.T, client *http.Client, url string) *http.Response {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s failed: %v", url, err)
	}
	return resp
}

func mustGetBody(t *testing.T, client *http.Client, url string) string {
	t.Helper()
	resp := mustGet(t, client, url)
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body := readAll(t, resp.Body)
		t.Fatalf("GET %s expected 200, got %d: %s", url, resp.StatusCode, body)
	}
	body := readAll(t, resp.Body)
	requireValidHTML(t, url, resp.Header.Get("Content-Type"), body)
	return body
}

func mustPostFormBodyHTMX(t *testing.T, client *http.Client, targetURL string, data url.Values) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(data.Encode()))
	if err != nil {
		t.Fatalf("POST %s failed to build request: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", targetURL, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body := readAll(t, resp.Body)
		t.Fatalf("POST %s expected 200, got %d: %s", targetURL, resp.StatusCode, body)
	}
	return readAll(t, resp.Body)
}

func mustPostFormBody(t *testing.T, client *http.Client, targetURL string, data url.Values) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(data.Encode()))
	if err != nil {
		t.Fatalf("POST %s failed to build request: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", targetURL, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body := readAll(t, resp.Body)
		t.Fatalf("POST %s expected 200, got %d: %s", targetURL, resp.StatusCode, body)
	}
	body := readAll(t, resp.Body)
	requireValidHTML(t, targetURL, resp.Header.Get("Content-Type"), body)
	return body
}

func mustStartRecipeGeneration(t *testing.T, client *http.Client, targetURL string, data url.Values) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(data.Encode()))
	if err != nil {
		t.Fatalf("POST %s failed to build request: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	noRedirectClient := *client
	noRedirectClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", targetURL, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusSeeOther {
		body := readAll(t, resp.Body)
		t.Fatalf("POST %s expected %d, got %d: %s", targetURL, http.StatusSeeOther, resp.StatusCode, body)
	}
	location, err := resp.Location()
	if err != nil {
		t.Fatalf("POST %s returned an invalid redirect: %v", targetURL, err)
	}
	return location.String()
}

func mustPostFormRedirectHTMX(t *testing.T, client *http.Client, targetURL string, data url.Values) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(data.Encode()))
	if err != nil {
		t.Fatalf("POST %s failed to build request: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s failed: %v", targetURL, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body := readAll(t, resp.Body)
		t.Fatalf("POST %s expected 200, got %d: %s", targetURL, resp.StatusCode, body)
	}
	redirect := resp.Header.Get("HX-Redirect")
	if redirect == "" {
		t.Fatalf("POST %s expected HX-Redirect header", targetURL)
	}
	return redirect
}

func followUntilRecipes(t *testing.T, client *http.Client, startURL string, expectProgress bool) (string, string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	current := startURL
	sawProgress := false
	for {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for recipes page starting at %s", startURL)
		}

		resp := mustGet(t, client, current)

		body := readAll(t, resp.Body)
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("failed to close response body: %v", err)
		}

		if isGenerationProgress(body) {
			sawProgress = true
			time.Sleep(100 * time.Millisecond)
			continue
		}

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected recipes page 200, got %d: %s", resp.StatusCode, body)
		}

		if sawProgress != expectProgress {
			t.Fatal("expected generation progress but never got it")
		}

		return current, body
	}
}

func isGenerationProgress(body string) bool {
	return strings.Contains(body, `hx-trigger="every 1s"`)
}

func extractLocationID(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`name="location" value="([^"]+)"`)
	match := re.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("expected locations page to include a recipe generation form")
	}
	return match[1]
}

func extractHiddenValue(t *testing.T, body, name string) string {
	t.Helper()
	re := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`)
	match := re.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("expected hidden input %q in page", name)
	}
	return match[1]
}

func extractRecipeHashes(t *testing.T, body string) []string {
	t.Helper()
	re := regexp.MustCompile(`<a href="/recipe/([^"]+)"`)
	matches := re.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		t.Fatalf("expected recipe links in page")
	}
	seen := make(map[string]struct{})
	var hashes []string
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		if _, ok := seen[match[1]]; ok {
			continue
		}
		seen[match[1]] = struct{}{}
		hashes = append(hashes, match[1])
	}
	return hashes
}

func extractRecipeTitleForHash(t *testing.T, body, hash string) string {
	t.Helper()
	re := regexp.MustCompile(`<a href="/recipe/` + regexp.QuoteMeta(hash) + `"[^>]*>\s*([^<]+)\s*</a>`)
	match := re.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("expected finalized page to include title link for hash %q", hash)
	}
	return strings.TrimSpace(match[1])
}

func extractRecipesHash(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`/recipes/([^"/?]+)/regenerate`)
	match := re.FindStringSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("expected recipes page to include regenerate form action hash")
	}
	return match[1]
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("failed to read response body: %v", err)
	}
	return string(data)
}

func requireValidHTML(t *testing.T, url, contentType, body string) {
	t.Helper()
	if strings.TrimSpace(body) == "" {
		t.Fatalf("GET %s returned empty body", url)
	}
	if contentType != "" && !strings.Contains(strings.ToLower(contentType), "text/html") {
		t.Fatalf("GET %s expected HTML content-type, got %q", url, contentType)
	}
	if !strings.Contains(strings.ToLower(body), "<html") {
		t.Fatalf("GET %s expected HTML body, missing <html> tag", url)
	}
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("GET %s returned invalid HTML: %v", url, err)
	}
	if !hasElement(doc, "body") {
		t.Fatalf("GET %s expected HTML body element", url)
	}
}

func hasElement(n *html.Node, name string) bool {
	if n.Type == html.ElementNode && n.Data == name {
		return true
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if hasElement(child, name) {
			return true
		}
	}
	return false
}
