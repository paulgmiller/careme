package templates

import (
	"bytes"
	"context"
	"html/template"
	"io/fs"
	"strings"
	"testing"

	"careme/internal/config"
	"careme/internal/logsetup"
	"careme/internal/seasons"
	"careme/internal/static"
	utypes "careme/internal/users/types"

	"github.com/stretchr/testify/assert"
	"golang.org/x/net/html"
)

func TestRecipeImageURLsUseCloudflareForCaremeHosts(t *testing.T) {
	t.Parallel()

	const hash = "recipe_hash=="
	assert.Equal(
		t,
		"/cdn-cgi/image/width=480,quality=75,format=jpeg,onerror=redirect/recipe/recipe_hash==/image",
		smallRecipeImage("https://careme.cooking", hash).Path,
	)
	assert.Equal(
		t,
		"https://test.careme.cooking/cdn-cgi/image/width=752,quality=75,format=jpeg,onerror=redirect/recipe/recipe_hash==/image",
		emailRecipeImageURL("https://test.careme.cooking/", hash),
	)
}

func TestRecipeImageURLsUseOriginalOutsideCloudflare(t *testing.T) {
	t.Parallel()

	const hash = "recipe_hash=="
	assert.Equal(t, "/recipe/recipe_hash==/image", smallRecipeImage("http://localhost:8080", hash).Path)
	assert.Equal(t, "https://careme.example/recipe/recipe_hash==/image", emailRecipeImageURL("https://careme.example", hash))
}

func TestSmallImage(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"https://careme.cooking", "https://test.careme.cooking/"} {
		preview := smallRecipeImage(origin, "recipe_hash==")
		assert.Equal(t, strings.TrimRight(origin, "/")+preview.Path, preview.URL)
		assert.Equal(t, "/cdn-cgi/image/width=480,quality=75,format=jpeg,onerror=redirect/recipe/recipe_hash==/image", preview.Path)
		assert.Equal(t, 480, preview.Width)
		assert.Equal(t, 480, preview.Height)
		assert.Equal(t, "image/jpeg", preview.Type)
	}
	for _, origin := range []string{"http://localhost:8080", "https://careme.example", "https://careme.cooking.example"} {
		preview := smallRecipeImage(origin, "hash")
		assert.Equal(t, origin+"/recipe/hash/image", preview.URL)
		assert.Equal(t, "/recipe/hash/image", preview.Path)
		assert.Empty(t, preview.Type)
		assert.Zero(t, preview.Width)
		assert.Zero(t, preview.Height)
	}
}

func TestClarityScriptIncludesSessionID(t *testing.T) {
	prev := Clarityproject
	t.Cleanup(func() {
		Clarityproject = prev
	})
	Clarityproject = "proj-123"

	script := string(ClarityScript(logsetup.WithSessionID(context.Background(), "sess-123")))
	if !strings.Contains(script, `www.clarity.ms/tag/`) {
		t.Fatal("expected clarity script url")
	}
	if !strings.Contains(script, `window.clarity("identify", "sess-123", "sess-123")`) {
		t.Fatalf("expected identify call in script, got %q", script)
	}
}

func TestClarityScriptOmitsIdentifyWhenSessionIDEmpty(t *testing.T) {
	prev := Clarityproject
	t.Cleanup(func() {
		Clarityproject = prev
	})
	Clarityproject = "proj-123"

	script := string(ClarityScript(context.Background()))
	if strings.Contains(script, `window.clarity("identify"`) {
		t.Fatalf("did not expect identify call in script, got %q", script)
	}
}

func TestGoogleTagNoScriptIncludesContainerID(t *testing.T) {
	prev := GoogleTagManagerID
	t.Cleanup(func() {
		GoogleTagManagerID = prev
	})
	GoogleTagManagerID = "GTM-KP55TPW6"

	script := string(googleTagNoScript())
	if !strings.Contains(script, `www.googletagmanager.com/ns.html?id=GTM-KP55TPW6`) {
		t.Fatalf("expected GTM noscript iframe URL, got %q", script)
	}
	if !strings.Contains(script, `<!-- Google Tag Manager (noscript) -->`) {
		t.Fatalf("expected GTM noscript comments, got %q", script)
	}
}

func TestGuestGenerationCopyMatchesFreeBuildBehavior(t *testing.T) {
	locationsBody, err := htmlFiles.ReadFile("locations.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(locationsBody), "building recipes requires signing in") {
		t.Fatal("locations page should not claim that all recipe building requires sign-in")
	}

	homeBody, err := htmlFiles.ReadFile("home.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(homeBody), "Build two recipe lists free") {
		t.Fatal("home page should explain the two free recipe builds")
	}

	aboutBody, err := htmlFiles.ReadFile("about.html")
	if err != nil {
		t.Fatal(err)
	}
	assert.Contains(t, string(aboutBody), "build two recipe lists without an account")
}

func TestFullPageTemplatesIncludeSeasonalBackground(t *testing.T) {
	for _, name := range []string{
		"account_required.html",
		"about.html",
		"critique.html",
		"farmersmarket.html",
		"home.html",
		"locations.html",
		"privacy.html",
		"recipe.html",
		"shoppinglist.html",
		"spinner.html",
		"user.html",
	} {
		t.Run(name, func(t *testing.T) {
			body, err := htmlFiles.ReadFile(name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			if !strings.Contains(string(body), `{{template "seasonal_background" .}}`) {
				t.Fatalf("%s should include seasonal background", name)
			}
			doc, err := html.Parse(strings.NewReader(string(body)))
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			mainClasses, ok := firstElementClasses(doc, "main")
			if !ok {
				t.Fatalf("%s should include a main element", name)
			}
			for _, class := range []string{"relative", "px-4"} {
				if !mainClasses[class] {
					t.Fatalf("%s should keep page content in a relative main container with class %q", name, class)
				}
			}
			if name != "user.html" && !mainClasses["z-10"] {
				t.Fatalf("%s should layer page content above the seasonal background", name)
			}
		})
	}
}

func TestBrowserPageTemplatesIncludeAppHead(t *testing.T) {
	nonAppPages := map[string]bool{
		"auth_establish.html": true,
		"mail.html":           true,
	}

	names, err := fs.Glob(htmlFiles, "*.html")
	if err != nil {
		t.Fatalf("glob templates: %v", err)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			body, err := htmlFiles.ReadFile(name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			rendered := string(body)
			if strings.Contains(rendered, `{{template "page_head" .Page}}`) {
				head, err := htmlFiles.ReadFile("page_head.html")
				if err != nil {
					t.Fatal(err)
				}
				rendered += string(head)
			}
			if !strings.Contains(rendered, "<head") || nonAppPages[name] {
				return
			}
			if !strings.Contains(rendered, `{{template "app_head" .Style}}`) {
				t.Fatalf("%s should include app_head for PWA metadata", name)
			}
		})
	}
}

func TestBrowserPageTemplatesDisablePinchZoom(t *testing.T) {
	nonBrowserPages := map[string]bool{
		"mail.html": true,
	}

	names, err := fs.Glob(htmlFiles, "*.html")
	if err != nil {
		t.Fatalf("glob templates: %v", err)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			if nonBrowserPages[name] {
				return
			}
			body, err := htmlFiles.ReadFile(name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			rendered := string(body)
			if strings.Contains(rendered, `{{template "page_head" .Page}}`) {
				head, err := htmlFiles.ReadFile("page_head.html")
				if err != nil {
					t.Fatal(err)
				}
				rendered += string(head)
			}
			if !strings.Contains(rendered, "<head") {
				return
			}
			if !strings.Contains(rendered, `content="width=device-width, initial-scale=1, maximum-scale=1, user-scalable=no"`) {
				t.Fatalf("%s should disable pinch zoom in the viewport metadata", name)
			}
		})
	}
}

func firstElementClasses(node *html.Node, element string) (map[string]bool, bool) {
	if node.Type == html.ElementNode && node.Data == element {
		classes := make(map[string]bool)
		for _, attr := range node.Attr {
			if attr.Key != "class" {
				continue
			}
			for class := range strings.FieldsSeq(attr.Val) {
				classes[class] = true
			}
			return classes, true
		}
		return classes, true
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if classes, ok := firstElementClasses(child, element); ok {
			return classes, true
		}
	}
	return nil, false
}

// Content-derived page titles are covered by the recipe page rendering tests.
func TestStaticTemplatePageTitlesAreUnique(t *testing.T) {
	titles := make(map[string]string)
	for _, name := range []string{
		"about.html",
		"auth_establish.html",
		"critique.html",
		"farmersmarket.html",
		"home.html",
		"locations.html",
		"mail.html",
		"privacy.html",
		"spinner.html",
		"user.html",
	} {
		body, err := htmlFiles.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		title, ok := templateTitle(string(body))
		if !ok {
			t.Fatalf("%s should include a title", name)
		}
		if previous, exists := titles[title]; exists {
			t.Fatalf("%s and %s should not share title %q", previous, name, title)
		}
		titles[title] = name
	}
}

func templateTitle(body string) (string, bool) {
	start := strings.Index(body, "<title>")
	if start == -1 {
		return "", false
	}
	start += len("<title>")
	end := strings.Index(body[start:], "</title>")
	if end == -1 {
		return "", false
	}
	return strings.TrimSpace(body[start : start+end]), true
}

func TestAboutTemplateRendersValidHTML(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	data := NewAboutPageData(context.Background(), seasons.GetCurrentStyle())

	var buf bytes.Buffer
	if err := About.Execute(&buf, data); err != nil {
		t.Fatalf("About.Execute() error = %v", err)
	}

	rendered := buf.String()
	if rendered == "" {
		t.Fatal("about page rendered empty HTML")
	}
	if !strings.Contains(rendered, `<meta name="description" content="Learn how Careme helps home cooks find fresh nearby ingredients, plan practical recipes, and cook more often." />`) {
		t.Fatalf("about page should include meta description, body: %s", rendered)
	}
	if _, err := html.Parse(strings.NewReader(rendered)); err != nil {
		t.Fatalf("about page rendered invalid HTML: %v\nHTML:\n%s", err, rendered)
	}
	for _, sectionID := range []string{`id="album"`, `id="ethos"`, `id="follow"`, `id="install"`, `id="faq"`, `id="github"`} {
		if !strings.Contains(rendered, sectionID) {
			t.Fatalf("about page should include %s section, body: %s", sectionID, rendered)
		}
	}
	for _, heading := range []string{">Album</h2>", "Ethos", ">Follow Careme</h2>", ">Install the app</h2>", ">FAQ</h2>", ">GitHub</h2>"} {
		if !strings.Contains(rendered, heading) {
			t.Fatalf("about page should include %q heading, body: %s", heading, rendered)
		}
	}
	for _, link := range []string{
		"https://github.com/paulgmiller/careme/issues/472",
		"https://www.facebook.com/careme.cooking",
		"https://bsky.app/profile/northbriton.net",
		"https://play.google.com/store/apps/details?id=cooking.careme",
		"https://github.com/paulgmiller/careme",
	} {
		if !strings.Contains(rendered, link) {
			t.Fatalf("about page should include %q link, body: %s", link, rendered)
		}
	}
	for _, label := range []string{`aria-label="Facebook"`, `aria-label="Instagram coming soon"`, `aria-label="Bluesky"`, `alt="Get it on Google Play"`} {
		if !strings.Contains(rendered, label) {
			t.Fatalf("about page should include %s social label, body: %s", label, rendered)
		}
	}
	for _, appCopy := range []string{"keep saved recipes available offline", "Coming soon for Apple"} {
		if !strings.Contains(rendered, appCopy) {
			t.Fatalf("about page should include %q app copy, body: %s", appCopy, rendered)
		}
	}
	if !strings.Contains(rendered, "connect with one partner from Your Kitchen") {
		t.Fatalf("about page should explain partner sharing, body: %s", rendered)
	}
	if strings.Contains(rendered, `id="privacy"`) {
		t.Fatalf("about page should not include old privacy section, body: %s", rendered)
	}
	for _, oldHeading := range []string{"1. Album", "2. Ethos", "3. Follow Careme", "4. FAQ", "5. GitHub"} {
		if strings.Contains(rendered, oldHeading) {
			t.Fatalf("about page should not include numbered heading %q, body: %s", oldHeading, rendered)
		}
	}
	if got := strings.Count(rendered, `data-full="`); got != len(data.AlbumPhotos) {
		t.Fatalf("about page should render %d album photos, got %d", len(data.AlbumPhotos), got)
	}
	wantCaptions := 0
	for _, photo := range data.AlbumPhotos {
		if photo.RecipeHash != "" {
			wantCaptions++
		}
	}
	if got := strings.Count(rendered, `data-caption='`); got != wantCaptions {
		t.Fatalf("about page should render %d recipe captions, got %d", wantCaptions, got)
	}
	if !strings.Contains(rendered, "Dungeness crab pasta") {
		t.Fatalf("about page should render album comments from Go data, body: %s", rendered)
	}
}

func TestPrivacyTemplateRendersGooglePlayDisclosureAndDeletionDetails(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	var buf bytes.Buffer
	if err := Privacy.Execute(&buf, NewPrivacyPageData(seasons.GetCurrentStyle())); err != nil {
		t.Fatalf("Privacy.Execute() error = %v", err)
	}

	rendered := buf.String()
	if _, err := html.Parse(strings.NewReader(rendered)); err != nil {
		t.Fatalf("privacy page rendered invalid HTML: %v\nHTML:\n%s", err, rendered)
	}
	for _, disclosure := range []string{
		"North Briton LLC",
		"does not sell or rent your personal information",
		"recipes you save or dismiss",
		"written feedback",
		"OpenAI",
		"Google Gemini",
		"Microsoft Clarity",
		"Google Tag Manager",
		`id="retention"`,
		`id="delete"`,
		"Careme account deletion request",
		"chef@careme.cooking",
	} {
		if !strings.Contains(rendered, disclosure) {
			t.Fatalf("privacy page should include %q, body: %s", disclosure, rendered)
		}
	}
	if strings.Contains(rendered, `www.clarity.ms`) || strings.Contains(rendered, `www.googletagmanager.com`) {
		t.Fatalf("privacy page should not load analytics or tag-manager scripts, body: %s", rendered)
	}
}

func TestTemperatureGuideTemplateRendersChefGuidance(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	var buf bytes.Buffer
	if err := TemperatureGuide.Execute(&buf, NewTemperatureGuidePageData(seasons.GetCurrentStyle())); err != nil {
		t.Fatalf("TemperatureGuide.Execute() error = %v", err)
	}

	rendered := buf.String()
	if _, err := html.Parse(strings.NewReader(rendered)); err != nil {
		t.Fatalf("temperature guide rendered invalid HTML: %v\nHTML:\n%s", err, rendered)
	}
	for _, want := range []string{
		"Heat and doneness",
		"Beef and lamb",
		"125 to 130°F",
		"Pork",
		"Ground meat",
		"160°F",
		"Poultry",
		"165°F",
		"Fish and shellfish",
		"Eggs",
		"https://www.fda.gov/media/107000/download",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("temperature guide should include %q, body: %s", want, rendered)
		}
	}
	for _, unwanted := range []string{
		"U.S. safe minimum temperatures",
		"<table",
	} {
		if strings.Contains(rendered, unwanted) {
			t.Fatalf("temperature guide should not include %q, body: %s", unwanted, rendered)
		}
	}
}

func TestSpinTemplateIncludesClerkRefreshWhenEnabled(t *testing.T) {
	cfg := &config.Config{}
	cfg.Clerk.PublishableKey = "pk_test_123"
	if err := Init(cfg); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	t.Cleanup(func() {
		if err := Init(&config.Config{}); err != nil {
			t.Fatalf("cleanup Init() error = %v", err)
		}
	})

	data := struct {
		ClarityScript   template.HTML
		GoogleTagScript template.HTML
		Style           seasons.Style
		ServerSignedIn  bool
		RefreshInterval string
		StatusMessage   string
		CurrentPath     string
		RetryPath       string
	}{
		Style:           seasons.GetCurrentStyle(),
		ServerSignedIn:  false,
		RefreshInterval: "10",
		StatusMessage:   "Ingredients are ready. Building your recipes.",
		CurrentPath:     "/recipes?h=abc",
	}

	var buf bytes.Buffer
	if err := Spin.Execute(&buf, data); err != nil {
		t.Fatalf("Spin.Execute() error = %v", err)
	}

	rendered := buf.String()
	if !strings.Contains(rendered, `data-clerk-publishable-key="pk_test_123"`) {
		t.Fatalf("spinner page should include Clerk bootstrap script, body: %s", rendered)
	}
	if !strings.Contains(rendered, `const serverSignedIn =`) || !strings.Contains(rendered, `!serverSignedIn && clerkSignedIn`) {
		t.Fatalf("spinner page should pass server sign-in state to Clerk refresh logic, body: %s", rendered)
	}
	if !strings.Contains(rendered, data.StatusMessage) {
		t.Fatalf("spinner page should render status message, body: %s", rendered)
	}
	if strings.Contains(rendered, `http-equiv="refresh"`) {
		t.Fatalf("spinner page should use htmx polling instead of meta refresh, body: %s", rendered)
	}
	if !strings.Contains(rendered, `<script src="/static/htmx@2.0.10.js"></script>`) ||
		!strings.Contains(rendered, `hx-get="/recipes?h=abc"`) ||
		!strings.Contains(rendered, `hx-trigger="load delay:10s"`) {
		t.Fatalf("spinner page should poll with htmx, body: %s", rendered)
	}
}

func TestFarmersMarketTemplateRendersWithoutErrorField(t *testing.T) {
	cfg := &config.Config{}
	cfg.Clerk.PublishableKey = "pk_test_123"
	if err := Init(cfg); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	t.Cleanup(func() {
		if err := Init(&config.Config{}); err != nil {
			t.Fatalf("cleanup Init() error = %v", err)
		}
	})

	data := struct {
		ClarityScript   template.HTML
		GoogleTagScript template.HTML
		Style           seasons.Style
		ServerSignedIn  bool
	}{
		Style:          seasons.GetCurrentStyle(),
		ServerSignedIn: true,
	}

	var buf bytes.Buffer
	if err := FarmersMarket.Execute(&buf, data); err != nil {
		t.Fatalf("FarmersMarket.Execute() error = %v", err)
	}

	rendered := buf.String()
	if !strings.Contains(rendered, "Farmers market finds") {
		t.Fatalf("farmers market page should render title, body: %s", rendered)
	}
	if strings.Contains(rendered, `.Error`) {
		t.Fatalf("farmers market page should not reference an Error field, body: %s", rendered)
	}
	if !strings.Contains(rendered, `const serverSignedIn =`) || !strings.Contains(rendered, `true`) {
		t.Fatalf("farmers market page should pass server sign-in state to Clerk refresh logic, body: %s", rendered)
	}
}

func TestClerkJSScriptsUsePinnedVersion(t *testing.T) {
	for _, name := range []string{"auth_establish.html", "clerk_refresh.html"} {
		t.Run(name, func(t *testing.T) {
			body, err := htmlFiles.ReadFile(name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			rendered := string(body)
			if strings.Contains(rendered, "@latest") {
				t.Fatalf("%s should not use @latest for ClerkJS", name)
			}
			if !strings.Contains(rendered, "@{{ClerkJSVersion}}") {
				t.Fatalf("%s should use pinned ClerkJS template helper", name)
			}
		})
	}

	if clerkJSVersion == "" {
		t.Fatal("clerkJSVersion should be pinned")
	}
}

func TestUserTemplateLoadsClerkBillingScriptWhenEnabled(t *testing.T) {
	cfg := &config.Config{}
	cfg.Clerk.PublishableKey = "pk_test_123"
	cfg.Clerk.Domain = "clerk.example.com"
	if err := Init(cfg); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	t.Cleanup(func() {
		if err := Init(&config.Config{}); err != nil {
			t.Fatalf("cleanup Init() error = %v", err)
		}
	})

	data := struct {
		ClarityScript     template.HTML
		GoogleTagScript   template.HTML
		Style             seasons.Style
		User              *utypes.User
		Success           bool
		FavoriteStoreName string
		ChefNotes         string
		ActiveTab         string
		PastRecipes       []utypes.Recipe
		ServerSignedIn    bool
		PartnerEmail      string
		PartnerRecipes    []utypes.Recipe
		PartnerStage      string
	}{
		Style:          seasons.GetCurrentStyle(),
		User:           &utypes.User{Email: []string{"chef@example.com"}},
		ActiveTab:      "customize",
		ServerSignedIn: true,
	}

	var buf bytes.Buffer
	if err := User.Execute(&buf, data); err != nil {
		t.Fatalf("User.Execute() error = %v", err)
	}

	rendered := buf.String()
	if !strings.Contains(rendered, "chef@example.com") || !strings.Contains(rendered, `action="/logout"`) || !strings.Contains(rendered, "Sign out") {
		t.Fatalf("user page should include the signed-in account menu and sign-out action, body: %s", rendered)
	}
	if !strings.Contains(rendered, `data-clerk-pricing-table data-clerk-ui-bundle-url="https://clerk.example.com/npm/@clerk/ui@1/dist/ui.browser.js"`) {
		t.Fatalf("user page should pass Clerk UI bundle URL to billing script, body: %s", rendered)
	}
	if !strings.Contains(rendered, `<script src="`+static.AssetPath+`user-clerk-billing.js"></script>`) {
		t.Fatalf("user page should load Clerk billing script asset, body: %s", rendered)
	}
	if strings.Contains(rendered, `mountPricingTable`) {
		t.Fatalf("user page should not inline Clerk pricing table mount logic, body: %s", rendered)
	}
}

func TestSpinTemplatePreservesStatusLineBreaks(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	data := struct {
		ClarityScript   template.HTML
		GoogleTagScript template.HTML
		Style           seasons.Style
		ServerSignedIn  bool
		RefreshInterval string
		StatusMessage   string
		CurrentPath     string
		RetryPath       string
	}{
		Style:           seasons.GetCurrentStyle(),
		ServerSignedIn:  false,
		RefreshInterval: "10",
		StatusMessage:   "Considering ingredients\nHalf Off Spinach",
		CurrentPath:     "/recipes?h=abc",
	}

	var buf bytes.Buffer
	if err := Spin.Execute(&buf, data); err != nil {
		t.Fatalf("Spin.Execute() error = %v", err)
	}

	rendered := buf.String()
	if !strings.Contains(rendered, "whitespace-pre-line") {
		t.Fatalf("spinner status should render line breaks with CSS, body: %s", rendered)
	}
	if !strings.Contains(rendered, data.StatusMessage) {
		t.Fatalf("spinner status should keep newline text, body: %s", rendered)
	}
}

func TestFarmersMarketTemplateUsesHTMXUpload(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	data := struct {
		ClarityScript   template.HTML
		GoogleTagScript template.HTML
		Style           seasons.Style
		ServerSignedIn  bool
		Error           string
	}{
		Style: seasons.GetCurrentStyle(),
	}

	var buf bytes.Buffer
	if err := FarmersMarket.Execute(&buf, data); err != nil {
		t.Fatalf("FarmersMarket.Execute() error = %v", err)
	}

	rendered := buf.String()
	for _, want := range []string{
		`<script src="/static/htmx@2.0.10.js"></script>`,
		`id="farmers-market-error"`,
		`hx-post="/farmersmarket"`,
		`hx-encoding="multipart/form-data"`,
		`hx-target="#farmers-market-work"`,
		`<script type="module" src="` + static.AssetPath + `farmersmarket.js"></script>`,
		`Large photos are resized before upload`,
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("farmers market page should include %q, body: %s", want, rendered)
		}
	}
}

func TestAccountMenuLinksToKitchenTabs(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatal(err)
	}
	data := struct{ User *utypes.User }{User: &utypes.User{Email: []string{"chef@example.com"}}}
	var menu bytes.Buffer
	if err := Home.ExecuteTemplate(&menu, "account_widget", data); err != nil {
		t.Fatal(err)
	}
	assert.Regexp(t, `<a href="/user\?tab=past"[^>]*>\s*Past recipes\s*</a>`, menu.String())
	assert.Regexp(t, `<a href="/user\?tab=customize"[^>]*>\s*Customize\s*</a>`, menu.String())
}

func TestHomeTemplateRendersFavoriteStoreChefNotes(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	data := struct {
		ClarityScript     template.HTML
		GoogleTagScript   template.HTML
		User              *utypes.User
		FavoriteStoreName string
		ChefNotes         string
		BuildAction       string
		Style             seasons.Style
		ServerSignedIn    bool
	}{
		User: &utypes.User{
			Email:         []string{"chef@example.com"},
			FavoriteStore: "70500874",
		},
		FavoriteStoreName: "Ballard Market",
		Style:             seasons.GetCurrentStyle(),
		ServerSignedIn:    true,
	}

	var buf bytes.Buffer
	if err := Home.Execute(&buf, data); err != nil {
		t.Fatalf("Home.Execute() error = %v", err)
	}

	rendered := buf.String()
	if !strings.Contains(rendered, `<meta name="description" content="Careme helps you find nearby stores and cook fresh, seasonal recipes with ingredients that are close to home." />`) {
		t.Fatalf("home page should include meta description, body: %s", rendered)
	}
	if !strings.Contains(rendered, "Ballard Market") {
		t.Fatalf("home page should render favorite store name, body: %s", rendered)
	}
	if !strings.Contains(rendered, `id="favorite-store-chef-notes"`) {
		t.Fatalf("home page should render favorite store chef notes toggle control, body: %s", rendered)
	}
	if !strings.Contains(rendered, "Chef notes") {
		t.Fatalf("home page should render chef notes toggle, body: %s", rendered)
	}
	if !strings.Contains(rendered, `name="instructions"`) {
		t.Fatalf("home page should render instructions textarea, body: %s", rendered)
	}
	if !strings.Contains(rendered, `method="POST" action="/recipes"`) ||
		!strings.Contains(rendered, `name="location" value="70500874"`) {
		t.Fatalf("home page should render recipe generation form, body: %s", rendered)
	}
	if !strings.Contains(rendered, `<span class="sm:hidden">C</span>`) {
		t.Fatalf("home page should render compact mobile account initial, body: %s", rendered)
	}
	if !strings.Contains(rendered, `aria-label="Account menu"`) {
		t.Fatalf("home page should render accessible account menu label, body: %s", rendered)
	}
	if !strings.Contains(rendered, `<span class="hidden max-w-[14rem] truncate sm:block">chef@example.com</span>`) {
		t.Fatalf("home page should keep full account email for larger screens, body: %s", rendered)
	}
}

func TestHomeTemplateOmitsFavoriteStoreChefNotesWithoutFavoriteStore(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	data := struct {
		ClarityScript     template.HTML
		GoogleTagScript   template.HTML
		User              *utypes.User
		FavoriteStoreName string
		ChefNotes         string
		BuildAction       string
		Style             seasons.Style
		ServerSignedIn    bool
	}{
		User: &utypes.User{
			Email: []string{"chef@example.com"},
		},
		Style:          seasons.GetCurrentStyle(),
		ServerSignedIn: true,
	}

	var buf bytes.Buffer
	if err := Home.Execute(&buf, data); err != nil {
		t.Fatalf("Home.Execute() error = %v", err)
	}

	rendered := buf.String()
	if strings.Contains(rendered, `id="favorite-store-chef-notes"`) {
		t.Fatalf("home page should not render favorite store chef notes toggle without a favorite store, body: %s", rendered)
	}
	if strings.Contains(rendered, `for="favorite-store-chef-notes"`) {
		t.Fatalf("home page should not render favorite store chef notes label without a favorite store, body: %s", rendered)
	}
	if strings.Contains(rendered, "Chef notes") {
		t.Fatalf("home page should not render favorite store chef notes copy without a favorite store, body: %s", rendered)
	}
	if strings.Contains(rendered, `name="instructions"`) {
		t.Fatalf("home page should not render favorite store instructions field without a favorite store, body: %s", rendered)
	}
}

func TestHomeTemplateIncludesPWAMetadata(t *testing.T) {
	if err := Init(&config.Config{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	style := seasons.GetCurrentStyle()
	data := struct {
		ClarityScript   template.HTML
		GoogleTagScript template.HTML
		Style           seasons.Style
		User            *utypes.User
		ServerSignedIn  bool
	}{
		Style: style,
	}

	var buf bytes.Buffer
	if err := Home.Execute(&buf, data); err != nil {
		t.Fatalf("Home.Execute() error = %v", err)
	}

	rendered := buf.String()
	if !strings.Contains(rendered, `<link rel="manifest" href="/manifest.webmanifest">`) {
		t.Fatalf("home page should include manifest link, body: %s", rendered)
	}
	if !strings.Contains(rendered, `<meta name="theme-color" content="`+style.Colors.C50+`">`) {
		t.Fatalf("home page should use the page background color for PWA chrome, body: %s", rendered)
	}
	if !strings.Contains(rendered, `<link rel="apple-touch-icon" href="/static/app-icon-192.png">`) {
		t.Fatalf("home page should include app icon link, body: %s", rendered)
	}
	if !strings.Contains(rendered, `navigator.serviceWorker.register("/sw.js")`) {
		t.Fatalf("home page should register the service worker, body: %s", rendered)
	}
	if !strings.Contains(rendered, `CAREME_SYNC_SAVED_RECIPES`) {
		t.Fatalf("home page should tell the service worker to sync saved recipes, body: %s", rendered)
	}
	if strings.Contains(rendered, `new MessageChannel()`) || strings.Contains(rendered, `caremeSavedRecipesSynced`) {
		t.Fatalf("home page should not use acknowledgement or session state for saved recipe sync, body: %s", rendered)
	}
	if !strings.Contains(rendered, `careme:saved-recipes-changed`) {
		t.Fatalf("home page should refresh offline saved recipes after save changes, body: %s", rendered)
	}
	if !strings.Contains(rendered, `careme:recipe-saved`) || !strings.Contains(rendered, `publishCaremeConversion("recipe_save")`) {
		t.Fatalf("home page should publish successful recipe saves to the data layer, body: %s", rendered)
	}
	if !strings.Contains(rendered, `.get("conversion")`) ||
		!strings.Contains(rendered, `url.searchParams.delete("conversion")`) ||
		!strings.Contains(rendered, `publishCaremeConversion(eventName)`) ||
		!strings.Contains(rendered, `window.dataLayer.push({ event: eventName })`) {
		t.Fatalf("home page should consume conversion query events into the data layer, body: %s", rendered)
	}
}

func TestAuthEstablishTemplateChecksUserExistenceBeforeRedirect(t *testing.T) {
	cfg := &config.Config{}
	cfg.Clerk.PublishableKey = "pk_test_123"
	if err := Init(cfg); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	t.Cleanup(func() {
		if err := Init(&config.Config{}); err != nil {
			t.Fatalf("cleanup Init() error = %v", err)
		}
	})

	data := struct {
		PublishableKey  string
		GoogleTagScript template.HTML
		UserExistsURL   string
		ReturnTo        string
	}{
		PublishableKey: "pk_test_123",
		UserExistsURL:  "/auth/user-exists",
		ReturnTo:       "/recipe/hash",
	}

	var buf bytes.Buffer
	if err := AuthEstablish.Execute(&buf, data); err != nil {
		t.Fatalf("AuthEstablish.Execute() error = %v", err)
	}

	rendered := buf.String()
	if !strings.Contains(rendered, `const returnTo = "\/recipe\/hash" || "/";`) {
		t.Fatalf("auth establish page should inline return target, body: %s", rendered)
	}
	if !strings.Contains(rendered, `const userExistsURL = "\/auth\/user-exists";`) {
		t.Fatalf("auth establish page should inline user exists endpoint, body: %s", rendered)
	}
	if !strings.Contains(rendered, `fetch(userExistsURL, {`) {
		t.Fatalf("auth establish page should call user exists endpoint, body: %s", rendered)
	}
	if strings.Contains(rendered, `for (let attempt = 0; attempt < 5; attempt++)`) {
		t.Fatalf("auth establish page should not retry user exists check, body: %s", rendered)
	}
	if !strings.Contains(rendered, `if (!payload.exists) {`) {
		t.Fatalf("auth establish page should gate conversion on missing user, body: %s", rendered)
	}
	if !strings.Contains(rendered, `finishRedirect("signup_completed")`) {
		t.Fatalf("auth establish page should redirect new users with the signup conversion, body: %s", rendered)
	}
	if !strings.Contains(rendered, `destination.searchParams.set("conversion", conversionEvent)`) {
		t.Fatalf("auth establish page should add the conversion query argument, body: %s", rendered)
	}
	if strings.Contains(rendered, `eventCallback`) || strings.Contains(rendered, `eventTimeout`) {
		t.Fatalf("auth establish page should defer conversion publishing to the destination, body: %s", rendered)
	}
	if !strings.Contains(rendered, "console.warn(`auth user exists failed: ${response.status}`)") {
		t.Fatalf("auth establish page should log when user exists endpoint returns a failure, body: %s", rendered)
	}
	if strings.Contains(rendered, `.catch((error) => {`) {
		t.Fatalf("auth establish page should not use a catch handler for user exists failures, body: %s", rendered)
	}
}
