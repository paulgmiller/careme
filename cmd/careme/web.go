package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"careme/internal/admin"
	"careme/internal/ai"
	"careme/internal/appredirect"
	"careme/internal/auth"
	"careme/internal/campaigns"
	"careme/internal/config"
	"careme/internal/farmersmarket"
	"careme/internal/httpx"
	"careme/internal/ingredients"
	ingredientgrading "careme/internal/ingredients/grading"
	"careme/internal/locations"
	"careme/internal/providerregistry"
	"careme/internal/recipes"
	"careme/internal/recipes/critique"
	"careme/internal/recipes/producescore"
	"careme/internal/recipes/prompts"
	"careme/internal/recipes/status"
	"careme/internal/routing"
	"careme/internal/seasons"
	"careme/internal/sitemap"
	"careme/internal/static"
	"careme/internal/templates"
	"careme/internal/users"
	"careme/internal/watchdog"

	cachepkg "careme/internal/cache"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

type waiter interface {
	Wait()
}

func runServer(cfg *config.Config, addr string) error {
	cache, err := cachepkg.MakeCache()
	if err != nil {
		return fmt.Errorf("failed to create cache: %w", err)
	}
	imageCache, err := cachepkg.EnsureCache(recipes.RecipeImagesContainer)
	if err != nil {
		return fmt.Errorf("failed to create recipe image cache: %w", err)
	}

	farmersMarketCache, err := cachepkg.EnsureCache(farmersmarket.Container)
	if err != nil {
		return fmt.Errorf("failed to create farmers market cache: %w", err)
	}

	handler, waiters, err := newWebHandler(cfg, cache, imageCache, farmersMarketCache)
	if err != nil {
		return err
	}
	var drainDelay time.Duration
	if !cfg.Mocks.Enable {
		drainDelay = 5 * time.Second // Allow ingress to update before shutdown.
	}
	return serve(addr, handler, waiters, drainDelay)
}

func newWebHandler(cfg *config.Config, cache, imageCache, farmersMarketCache cachepkg.ListCache) (http.Handler, []waiter, error) {
	authClient, err := auth.NewFromConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create auth client: %w", err)
	}

	rootMux := http.NewServeMux()
	// Only app routes refresh the session cookie so static assets stay cacheable
	// and health probes do not extend browser sessions.
	appRoutes := routing.Wrap(rootMux, updateSessionCookie)
	infraRoutes := rootMux

	authClient.Register(appRoutes)
	static.Register(infraRoutes)
	appredirect.Register(infraRoutes)

	userStorage := users.NewStorage(cache)
	ro := &readyOnce{}
	watchdogServer := watchdog.Server{}
	centroids := locations.LoadCentroids()
	providers := providerregistry.NewFactory(cfg)
	locationBackends, err := providers.NewLocationBackends(centroids)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create location server: %w", err)
	}
	locationStorage, err := locations.New(cache, centroids, locationBackends)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create location server: %w", err)
	}

	images := recipes.NewImageStore(imageCache)
	var generator recipes.Generator
	var imageProvider recipes.ImageGen
	var marketExtractor farmersmarket.IngredientExtractor
	var shoppingMerger recipes.ShoppingQuantityMerger
	var waiters []waiter
	if cfg.Mocks.Enable {
		imageProvider = recipes.NewMockImageGen()
		generator = newMockRecipeGenerator(cfg.Mocks, cache, images, imageProvider)
		marketExtractor = farmersmarket.MockExtractor{}
		shoppingMerger = recipes.SimpleShoppingQuantityMerger{}
	} else {
		aiHTTPClient := &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}
		grader := ingredientgrading.NewManager(cfg, cache, aiHTTPClient)
		critiquer := critique.NewManager(cfg, cache, aiHTTPClient)
		ro.add(critiquer)

		aiclient := ai.NewClient(cfg.AI, aiHTTPClient, prompts.NewCacheRecorder(cache))
		shoppingMerger = aiclient
		imageProvider = aiclient
		marketExtractor = aiclient
		ro.add(aiclient)
		backends, err := providers.NewStaplesBackends()
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create staples backends: %w", err)
		}
		staples := recipes.NewCachedStaplesService(backends, cache, grader)
		watchdogServer.Add("staples", recipes.NewStaplesWatchdog(locationStorage, staples), 6.*time.Hour)
		ss := status.NewStore(cache)
		postJobs := recipes.PostRecipeJobs{
			recipes.NewRecipeImageGenerator(images, aiclient),
			recipes.NewRecipeWineGenerator(cache, aiclient, staples),
		}.Background()

		generator, err = recipes.NewGenerator(aiclient, critiquer, staples, ss,
			recipes.IO(cache), postJobs)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create recipe generator: %w", err)
		}
		waiters = append(waiters, critiquer, postJobs)
	}
	watchdogServer.Register(infraRoutes)

	userHandler := users.NewHandler(userStorage, locationStorage, authClient, users.NewUnsubscribeTokenFactory(*cfg), cfg.ResolvedPublicOrigin())
	userHandler.Register(appRoutes)

	locationServer := locations.NewServer(locationStorage, centroids, userStorage, producescore.NewCachedProduceScorer(recipes.IO(cache)))
	ro.add(locationServer)
	locationServer.Register(appRoutes, authClient)

	farmersMarketStore := farmersmarket.NewStore(farmersMarketCache)
	farmersMarketUploader := farmersmarket.NewUploader(farmersMarketStore)
	farmersMarketHandler := farmersmarket.NewHandler(farmersMarketUploader, farmersMarketCache, authClient, marketExtractor)
	farmersMarketHandler.Register(appRoutes)
	waiters = append(waiters, farmersMarketHandler)

	sitemapHandler := sitemap.New(cache, cfg.ResolvedPublicOrigin(), locationStorage)
	sitemapHandler.Register(infraRoutes)

	if err := providers.RegisterOrders(appRoutes, providerregistry.OrderOptions{Cache: cache, Auth: authClient}); err != nil {
		return nil, nil, fmt.Errorf("register ordering: %w", err)
	}
	recipeHandler, err := recipes.NewHandler(userStorage, generator, locationStorage, cache, images, imageProvider, authClient, shoppingMerger, providers.NewOrderViewBuilder(cache))
	if err != nil {
		return nil, nil, fmt.Errorf("create recipe handler: %w", err)
	}
	recipeHandler.Register(appRoutes)
	waiters = append([]waiter{recipeHandler}, waiters...)

	registerAdmin(appRoutes, cfg, authClient, cache, userStorage)
	recipeIO := recipes.IO(cache)
	appRoutes.Handle("/critiques/{hash}", critique.CritiquePage(critique.NewStore(cache), recipeIO))

	registerInfoPages(appRoutes)
	campaigns.Register(appRoutes, userStorage, authClient, locationStorage, recipeIO)
	home{userStorage, locationStorage, authClient}.register(appRoutes)

	rootMux.Handle("/ready", ro)
	return rootMiddleware(authClient, rootMux), waiters, nil
}

func newMockRecipeGenerator(cfg config.MockConfig, cache cachepkg.ListCache, images recipes.ImageStore, imageProvider recipes.ImageGen) recipes.Generator {
	mc := critique.NewMock(cache)
	postJobs := recipes.PostRecipeJobs{
		recipes.NewRecipeImageGenerator(images, imageProvider),
		recipes.NewMockWineGenerator(cache),
	}
	mock := recipes.NewMockGenerator(recipes.IO(cache), mc, status.NewStore(cache), postJobs)
	if cfg.WaitForReview {
		release := make(chan struct{})
		mock.ReviewGate = release
		go func() {
			// A keypress or EOF releases both original and regenerated menus.
			var b [1]byte
			_, _ = os.Stdin.Read(b[:])
			close(release)
		}()
	}
	return mock
}

func registerAdmin(appRoutes routing.Registrar, cfg *config.Config, authClient auth.AuthClient, cache cachepkg.ListCache, userStorage *users.Storage) {
	adminMux := http.NewServeMux()
	adminMux.Handle("/{$}", admin.Page())
	adminMux.Handle("/users", users.AdminUsersPage(userStorage))
	adminMux.Handle("/users/{id}", users.AdminUserDetailPage(userStorage))
	recipeIO := recipes.IO(cache)
	adminMux.Handle("/params/{hash}", recipes.AdminParamsJSON(cache))
	adminMux.Handle("/prompt/menu/{hash}", prompts.AdminMenuPromptJSON(cache))
	adminMux.Handle("/prompt/recipe/{hash}", prompts.AdminRecipePromptJSON(cache))
	adminMux.Handle("/mealplan/{hash}", recipes.AdminMealPlanPage(recipeIO))
	ingredientsHandler := ingredients.NewHandler(cache)
	ingredientsHandler.Register(adminMux)
	appRoutes.Handle("/admin/", admin.New(cfg, authClient).Enforce(http.StripPrefix("/admin", adminMux)))
}

func registerInfoPages(appRoutes routing.Registrar) {
	appRoutes.HandleFunc("/about", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		data := templates.NewAboutPageData(ctx, seasons.GetCurrentStyle())
		if err := templates.About.Execute(w, data); err != nil {
			httpx.InternalError(ctx, w, err, "template error", "step", "about template execute error")
		}
	})
	appRoutes.HandleFunc("/privacy", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		data := templates.NewPrivacyPageData(seasons.GetCurrentStyle())
		if err := templates.Privacy.Execute(w, data); err != nil {
			httpx.InternalError(ctx, w, err, "template error", "step", "privacy template execute error")
		}
	})
	appRoutes.HandleFunc("GET /temperature-guide", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		data := templates.NewTemperatureGuidePageData(seasons.GetCurrentStyle())
		if err := templates.TemperatureGuide.Execute(w, data); err != nil {
			httpx.InternalError(ctx, w, err, "template error", "step", "temperature guide template execute error")
		}
	})
}

func serve(addr string, handler http.Handler, waiters []waiter, drainDelay time.Duration) error {
	// Honor -addr in every environment. Playwright uses 127.0.0.1:0 so the OS
	// assigns each parallel server an available port when it binds.
	// Listen explicitly because ListenAndServe doesn't expose the bound address.
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	server := &http.Server{
		Addr:    addr,
		Handler: handler,
	}

	// Channel to listen for errors coming from the server
	serverErrors := make(chan error, 1)

	go func() {
		// Playwright reads this address from stdout to connect to the assigned port.
		slog.Info("Serving Careme", "address", listener.Addr().String())
		serverErrors <- server.Serve(listener)
	}()

	// Channel to listen for interrupt or terminate signals
	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(shutdown)

	// Block until we receive a signal or server error
	select {
	case err := <-serverErrors:
		if err != nil && err != http.ErrServerClosed {
			return fmt.Errorf("server error: %w", err)
		}
		return nil
	case sig := <-shutdown:
		slog.Info("Shutdown signal received", "signal", sig)
		time.Sleep(drainDelay)
		return gracefulShutdown(server, waiters...)
	}
}

func gracefulShutdown(svr *http.Server, waiters ...waiter) error {
	// Give outstanding requests 25 seconds to complete (kubernetes has 30 second grace period)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	// Gracefully shutdown the HTTP server
	if err := svr.Shutdown(ctx); err != nil {
		slog.Error("Server shutdown error", "error", err)
		// Force close after timeout
		if closeErr := svr.Close(); closeErr != nil {
			slog.Error("Server close error", "error", closeErr)
		}
		return err
	}

	done := make(chan struct{})
	go func() {
		for _, wait := range waiters {
			wait.Wait()
		}
		close(done)
	}()

	// recipes can take several minutes to complete.
	ctx, cancel = context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// Wait for all recipe generation goroutines to complete
	slog.Info("Waiting for recipe generation goroutines to complete")

	select {
	case <-done:
		slog.Info("All recipe generation goroutines completed")
	case <-ctx.Done():
		slog.Warn("Timeout waiting for recipe generation goroutines")
		return ctx.Err()
	}
	return nil
}
