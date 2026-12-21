// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

// Main entry point for the OpenCHAMI Boot Service
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	_ "github.com/openchami/boot-service/pkg/apiversion"
	"github.com/openchami/fabrica/pkg/versioning"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/openchami/boot-service/pkg/clients/hsm"
)

var (
	cfgFile string
	config  *Config
)

// Config holds all configuration for the boot service
type Config struct {
	// Server Configuration
	Port         int    `mapstructure:"port"`
	Host         string `mapstructure:"host"`
	ReadTimeout  int    `mapstructure:"read_timeout"`
	WriteTimeout int    `mapstructure:"write_timeout"`
	IdleTimeout  int    `mapstructure:"idle_timeout"`

	// Storage and authentication settings selected by .fabrica.yaml.
	GeneratedFeatureConfig `mapstructure:",squash"`

	// Inbound JWT targeting for protected boot-service routes.
	JWTIssuer   string `mapstructure:"jwt_issuer"`
	JWTAudience string `mapstructure:"jwt_audience"`

	// Feature Flags
	EnableLegacyAPI bool `mapstructure:"enable_legacy_api"`

	// EnableMetrics starts the dedicated listener on MetricsPort. The metrics
	// on the main listener are selected by .fabrica.yaml at build time.
	EnableMetrics bool `mapstructure:"enable_metrics"`
	MetricsPort   int  `mapstructure:"metrics_port"`

	// HSM service-token exchange (when authentication is enabled)
	TokenSmithBootstrapToken            string `mapstructure:"tokensmith_bootstrap_token"`
	TokenSmithTargetService             string `mapstructure:"tokensmith_target_service"`
	TokenSmithBootstrapPolicyScopesHint string `mapstructure:"tokensmith_bootstrap_policy_scopes_hint"`
	TokenSmithRefreshSkewSec            int    `mapstructure:"tokensmith_refresh_skew_sec"`

	// Hardware State Manager Configuration (when enabled)
	HSMURL           string   `mapstructure:"hsm_url"`
	HSMSourceID      string   `mapstructure:"hsm_source_id"`
	HSMAdoptNodeUIDs []string `mapstructure:"hsm_adopt_node_uids"`
	HSMSyncEnabled   bool     `mapstructure:"hsm_sync_enabled"`
	HSMSyncInterval  int      `mapstructure:"hsm_sync_interval"` // in minutes
}

// DefaultConfig returns a configuration with sensible defaults
func DefaultConfig() *Config {
	config := &Config{
		Port:                                8080,
		Host:                                "0.0.0.0",
		ReadTimeout:                         30,
		WriteTimeout:                        30,
		IdleTimeout:                         120,
		EnableMetrics:                       false,
		EnableLegacyAPI:                     false,
		MetricsPort:                         9090,
		TokenSmithBootstrapToken:            "",
		TokenSmithTargetService:             "hsm",
		TokenSmithBootstrapPolicyScopesHint: "",
		TokenSmithRefreshSkewSec:            120,
		HSMURL:                              "",
		HSMSyncEnabled:                      true,
		HSMSyncInterval:                     5, // 5 minutes
	}
	applyGeneratedFeatureDefaults(config)

	// The generated defaults suit a new service. Authentication here stays opt-in:
	// it needs a JWKS URL to start, and tokensmith_url has no usable default.
	config.AuthEnabled = false
	config.TokenSmithURL = ""
	return config
}

var rootCmd = &cobra.Command{
	Use:   "boot-service",
	Short: "OpenCHAMI Boot Service",
	Long:  "A microservice for managing node boot configurations in OpenCHAMI",
}

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start the boot service server",
	Long:  "Start the HTTP server for the boot service with configurable features",
	RunE:  runServe,
}

func bindFlagsWithUnderscoreKeys(v *viper.Viper, flags *pflag.FlagSet) error {
	var bindErr error

	flags.VisitAll(func(flag *pflag.Flag) {
		if bindErr != nil {
			return
		}

		key := strings.ReplaceAll(flag.Name, "-", "_")
		bindErr = v.BindPFlag(key, flag)
	})

	return bindErr
}

func init() {

	cobra.OnInitialize(initConfig)

	// Server configuration flags
	serveCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is /etc/boot-service/config.yaml)")
	serveCmd.Flags().Int("port", 8080, "Port to listen on")
	serveCmd.Flags().String("host", "0.0.0.0", "Host to bind to")
	serveCmd.Flags().Int("read-timeout", 30, "Read timeout in seconds")
	serveCmd.Flags().Int("write-timeout", 30, "Write timeout in seconds")
	serveCmd.Flags().Int("idle-timeout", 120, "Idle timeout in seconds")

	// Storage and authentication flags selected by .fabrica.yaml
	registerGeneratedFeatureFlags(serveCmd.Flags())
	setFlagDefault(serveCmd.Flags(), "auth-enabled", "false")
	registerDeprecatedFlags(serveCmd.Flags())

	// Feature flags
	serveCmd.Flags().Bool("enable-metrics", false, "Start the dedicated metrics listener on --metrics-port")
	serveCmd.Flags().Bool("enable-legacy-api", true, "Enable legacy BSS API compatibility")
	serveCmd.Flags().Int("metrics-port", 9090, "Port for the dedicated metrics listener")

	// Authentication configuration flags
	serveCmd.Flags().String("tokensmith-url", "", "TokenSmith service URL for authentication")
	serveCmd.Flags().String("tokensmith-bootstrap-token", "", "Bootstrap token used to exchange HSM service tokens")
	serveCmd.Flags().String("tokensmith-target-service", "hsm", "Target service audience for HSM service token exchange")
	serveCmd.Flags().String("tokensmith-bootstrap-policy-scopes-hint", "", "Comma-separated scope hint from bootstrap token policy used for diagnostics only")
	serveCmd.Flags().Int("tokensmith-refresh-skew-sec", 120, "Refresh service tokens when this many seconds remain before expiry")

	// Hardware State Manager configuration flags
	serveCmd.Flags().String("hsm-url", "", "Hardware State Manager service URL (enables HSM when provided)")
	serveCmd.Flags().String("hsm-source-id", "", "Stable SMD inventory identity (enables node withdrawal when provided)")
	serveCmd.Flags().StringSlice("hsm-adopt-node-uids", nil, "Existing unmarked Node UIDs to adopt into this SMD inventory")
	serveCmd.Flags().Bool("hsm-sync-enabled", true, "Enable background sync with HSM")
	serveCmd.Flags().Int("hsm-sync-interval", 5, "HSM sync interval in minutes")

	// Bind flags to viper
	if err := bindFlagsWithUnderscoreKeys(viper.GetViper(), serveCmd.Flags()); err != nil {
		panic(fmt.Errorf("failed to bind serve flags: %w", err))
	}

	// Add commands
	rootCmd.AddCommand(serveCmd)
	rootCmd.AddCommand(NewVersionCommand())
	registerGeneratedFeatureCommands(rootCmd)
}

func initConfig() {
	config = DefaultConfig()

	// Setup configuration
	if cfgFile != "" {
		viper.SetConfigFile(cfgFile)
	} else {
		// Search for config in home directory
		viper.SetConfigName("config")
		viper.SetConfigType("yaml")
		viper.AddConfigPath(".")
		viper.AddConfigPath("/etc/boot-service/")
		if base, err := os.UserConfigDir(); err == nil {
			viper.AddConfigPath(filepath.Join(base, "boot-service"))
		}
	}

	// Enable environment variable overrides
	viper.SetEnvPrefix("BOOT_SERVICE")
	viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	viper.AutomaticEnv()

	// Read config file if it exists
	if err := viper.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			log.Printf("Error reading config file: %v", err)
		}
	} else {
		log.Printf("Using config file: %s", viper.ConfigFileUsed())
	}

	if err := applyDeprecatedConfig(viper.GetViper()); err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}

	// Unmarshal config
	if err := viper.Unmarshal(config); err != nil {
		log.Fatalf("Unable to decode into config struct: %v", err)
	}

	if err := validateConfig(*config); err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}
	if err := rejectUnsupportedAuthSettings(viper.GetViper(), *config); err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}
}

func main() {

	// Standardized TokenSmith env vars for cross-service UX consistency.
	viper.BindEnv("tokensmith_url", "TOKENSMITH_URL")                                                   //nolint:errcheck
	viper.BindEnv("tokensmith_bootstrap_token", "TOKENSMITH_BOOTSTRAP_TOKEN")                           //nolint:errcheck
	viper.BindEnv("tokensmith_target_service", "TOKENSMITH_TARGET_SERVICE")                             //nolint:errcheck
	viper.BindEnv("tokensmith_bootstrap_policy_scopes_hint", "TOKENSMITH_BOOTSTRAP_POLICY_SCOPES_HINT") //nolint:errcheck
	viper.BindEnv("tokensmith_refresh_skew_sec", "TOKENSMITH_REFRESH_SKEW_SEC")                         //nolint:errcheck

	if err := rootCmd.Execute(); err != nil {
		log.Fatal(err)
	}
}

func runServe(cmd *cobra.Command, args []string) error { //nolint:revive

	// Print startup configuration
	log.Printf("Starting boot service with configuration:")
	log.Printf("  Features: auth=%v, hsm=%v, metrics-listener=%v, legacy-api=%v",
		config.AuthEnabled, config.HSMURL != "", config.EnableMetrics, config.EnableLegacyAPI)

	// Initialize storage, metrics, and authentication selected by .fabrica.yaml.
	features, err := loadServerFeatures(cmd.Context(), config)
	if err != nil {
		return err
	}
	defer features.Close()

	// Register UID prefixes used by generated handlers when creating resources.
	if err := registerResourcePrefixes(); err != nil {
		return fmt.Errorf("failed to register resource prefixes: %w", err)
	}

	// Setup graceful shutdown context early so it can be used for background workers
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Initialize HSM client if configured
	// When HSM URL is provided, the service will use FlexibleBootScriptController
	// with HSM as the node provider for boot script generation
	var hsmClient *hsm.HSMClient
	var serviceTokenManager *hsm.ServiceTokenManager
	if config.HSMURL != "" {
		var err error
		hsmConfig := hsm.DefaultHSMConfig()
		hsmConfig.BaseURL = config.HSMURL

		hsmLogger := log.New(os.Stdout, "smd: ", log.LstdFlags)

		serviceTokenManager, err = initializeHSMServiceTokenManager(ctx, *config, hsmLogger)
		if err != nil {
			return err
		}
		if serviceTokenManager != nil {
			hsmConfig.ServiceTokenManager = serviceTokenManager
		}

		hsmClient, err = hsm.NewHSMClient(hsmConfig, hsmLogger)
		if err != nil {
			return fmt.Errorf("failed to initialize HSM client: %w", err)
		}

		// Test HSM connectivity
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := hsmClient.Health(ctx); err != nil {
			log.Printf("Warning: HSM health check failed: %v", err)
			log.Printf("HSM integration will be available but may not be functional")
		} else {
			log.Printf("HSM integration enabled and healthy at: %s", config.HSMURL)
		}
	}

	if serviceTokenManager != nil {
		go serviceTokenManager.StartAutoRefresh(ctx)
	}

	boot, err := newBootRoutes(*config, hsmClient, ctx)
	if err != nil {
		return err
	}

	r := newRouter(*config, features, boot)

	if config.EnableMetrics {
		go startMetricsServer(*config, newMetricsHandler(features))
	}

	// Configure server
	server := &http.Server{
		Addr:         fmt.Sprintf("%s:%d", config.Host, config.Port),
		Handler:      r,
		ReadTimeout:  time.Duration(config.ReadTimeout) * time.Second,
		WriteTimeout: time.Duration(config.WriteTimeout) * time.Second,
		IdleTimeout:  time.Duration(config.IdleTimeout) * time.Second,
	}

	// Setup graceful shutdown handler

	go func() {
		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan

		log.Println("Shutting down server...")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("Server shutdown error: %v", err)
		}
		cancel()
	}()

	// Start server
	logStartupConfiguration(config, server.Addr)
	log.Println("Modern API available at: /nodes, /bootconfigurations")
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("server failed: %v", err)
	}

	<-ctx.Done()
	log.Println("Server stopped")
	return nil
}

// newRouter builds the HTTP route tree. Everything added to the protected group
// requires a valid token when authentication is enabled, so a new route belongs
// in the public group only if callers cannot hold a token.
func newRouter(config Config, features *generatedFeatureSet, boot *bootRoutes) chi.Router {
	r := chi.NewRouter()

	// Add all middleware first, before any routes
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(skipHealthLogging)
	r.Use(middleware.Recoverer)
	// Generated chi routes are registered with trailing slashes, while existing
	// clients use slashless resource paths. RedirectSlashes preserves that
	// compatibility without hand-editing generated route registrations.
	r.Use(middleware.RedirectSlashes)
	r.Use(middleware.Timeout(time.Duration(config.ReadTimeout) * time.Second))
	features.Use(r)
	r.Use(versioning.VersionNegotiationMiddleware(versioning.GlobalVersionRegistry, nil))

	r.Group(func(public chi.Router) {
		public.Get("/health", func(w http.ResponseWriter, req *http.Request) { //nolint:revive
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"ok","service":"boot-service"}`)) //nolint:errcheck
		})
		RegisterGeneratedPublicRoutes(public)
		public.Get("/openapi.json", ServeOpenAPISpec)
		public.Get("/docs", ServeSwaggerUI)
		features.RegisterPublicRoutes(public)
		boot.registerPublic(public)
	})

	r.Group(func(protected chi.Router) {
		features.UseProtected(protected)
		if config.AuthEnabled && config.JWTIssuer != "" && config.JWTAudience != "" {
			protected.Use(requireTokenTarget(config.JWTIssuer, config.JWTAudience))
		}
		protected.Use(boot.invalidateOnWrite)
		RegisterGeneratedRoutes(protected)
		boot.registerProtected(protected)
	})

	return r
}

// newMetricsHandler serves the feature-selected public routes, which is where
// the generated /metrics route lives, for the dedicated metrics listener. It
// serves no metrics if .fabrica.yaml disables them.
func newMetricsHandler(features *generatedFeatureSet) http.Handler {
	r := chi.NewRouter()
	features.RegisterPublicRoutes(r)
	return r
}

// Disable /health logging
func skipHealthLogging(next http.Handler) http.Handler {
	loggedHandler := middleware.Logger(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		loggedHandler.ServeHTTP(w, r)
	})
}

func validateConfig(config Config) error {
	if config.Port <= 0 || config.Port > 65535 {
		return fmt.Errorf("invalid port: %d", config.Port)
	}
	if config.AuthEnabled && config.TokenSmithURL == "" {
		return fmt.Errorf("tokensmith-url is required when auth is enabled")
	}
	if config.TokenSmithRefreshSkewSec < 0 {
		return fmt.Errorf("tokensmith-refresh-skew-sec must be >= 0")
	}
	if len(config.HSMAdoptNodeUIDs) > 0 && (strings.TrimSpace(config.HSMSourceID) == "" || config.HSMURL == "" || !config.HSMSyncEnabled) {
		return fmt.Errorf("hsm_adopt_node_uids requires hsm_source_id, hsm_url, and enabled HSM sync")
	}
	return nil
}

func parseScopeHintCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	parts := strings.Split(raw, ",")
	scopes := make([]string, 0, len(parts))
	for _, part := range parts {
		scope := strings.TrimSpace(part)
		if scope != "" {
			scopes = append(scopes, scope)
		}
	}

	if len(scopes) == 0 {
		return nil
	}

	return scopes
}

func initializeHSMServiceTokenManager(ctx context.Context, config Config, hsmLogger *log.Logger) (*hsm.ServiceTokenManager, error) {
	if strings.TrimSpace(config.TokenSmithURL) == "" {
		return nil, nil
	}

	if !config.AuthEnabled {
		log.Printf("INFO: tokensmith URL ignored, auth disabled")
		return nil, nil
	}

	bootstrapToken := strings.TrimSpace(config.TokenSmithBootstrapToken)
	bootstrapSource := "config"
	if bootstrapToken == "" {
		bootstrapToken = strings.TrimSpace(os.Getenv("TOKENSMITH_BOOTSTRAP_TOKEN"))
		bootstrapSource = "env:TOKENSMITH_BOOTSTRAP_TOKEN"
	}
	if bootstrapToken == "" {
		return nil, fmt.Errorf("tokensmith bootstrap token is required when both hsm-url and tokensmith_url are set")
	}

	tokenConfig := hsm.DefaultTokenExchangeConfig()
	tokenConfig.TokenSmithURL = config.TokenSmithURL
	tokenConfig.BootstrapToken = bootstrapToken
	tokenConfig.TargetService = strings.TrimSpace(config.TokenSmithTargetService)
	tokenConfig.Scopes = parseScopeHintCSV(config.TokenSmithBootstrapPolicyScopesHint)
	tokenConfig.RefreshBefore = time.Duration(config.TokenSmithRefreshSkewSec) * time.Second

	tokenEndpoint := strings.TrimRight(tokenConfig.TokenSmithURL, "/") + "/oauth/token"
	log.Printf("HSM token exchange config: endpoint=%s target=%s scope_hint=%v bootstrap_token_present=%v bootstrap_token_source=%s",
		tokenEndpoint,
		tokenConfig.TargetService,
		tokenConfig.Scopes,
		bootstrapToken != "",
		bootstrapSource,
	)

	serviceTokenManager := hsm.NewServiceTokenManager(tokenConfig, hsmLogger)
	initialTokenCtx, initialTokenCancel := context.WithTimeout(ctx, 10*time.Second)
	defer initialTokenCancel()
	if err := serviceTokenManager.Initialize(initialTokenCtx); err != nil {
		return nil, fmt.Errorf("failed to initialize HSM service token manager: %w", err)
	}

	log.Printf("HSM auth enabled via TokenSmith service-token exchange (target=%s)", tokenConfig.TargetService)
	return serviceTokenManager, nil
}

func startMetricsServer(config Config, handler http.Handler) {
	metricsAddr := fmt.Sprintf("%s:%d", config.Host, config.MetricsPort)
	log.Printf("Metrics server starting on %s", metricsAddr)

	if err := http.ListenAndServe(metricsAddr, handler); err != nil {
		log.Printf("Metrics server error: %v", err)
	}
}
