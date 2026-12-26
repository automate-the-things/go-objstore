// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"

	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// Config holds the CLI configuration settings.
type Config struct {
	Backend        string
	BackendPath    string
	BackendBucket  string
	BackendRegion  string
	BackendURL     string
	OutputFormat   string
	Server         string // Server URL for remote operations (e.g., http://localhost:8080)
	ServerProtocol string // Server protocol: rest, grpc, or quic

	// Encryption settings
	EncryptionEnabled     bool
	EncryptionKeyID       string
	EncryptionBackend     string
	EncryptionBackendPath string
	EncryptionKMSPath     string

	// Archiver settings used by archive lifecycle policies in local mode.
	ArchiveVaultName string // AWS Glacier vault name (required for archive policies)
	ArchiveRegion    string // AWS region for the archiver (falls back to BackendRegion)

	// backendKeyEnclave and backendSecretEnclave hold the backend credentials
	// in locked, zeroized memory. They are unexported so the credentials can
	// only be reached through the enclave API, never copied out of the struct
	// by a consumer.
	backendKeyEnclave    enclave.ByteAccess
	backendSecretEnclave enclave.ByteAccess
}

// InitConfig initializes the configuration using Viper.
// Configuration priority: flags > env vars > config file > defaults.
func InitConfig(cfgFile string) (*viper.Viper, error) {
	v := viper.New()

	// Set defaults
	v.SetDefault("backend", "local")
	v.SetDefault("backend-path", "./storage")
	v.SetDefault("output-format", "text")

	// Set config file search paths
	if cfgFile != "" {
		// Use config file from the flag if provided
		v.SetConfigFile(cfgFile)
	} else {
		// Search for config in home directory and current directory
		home, err := os.UserHomeDir()
		if err == nil {
			v.AddConfigPath(home)
		}
		v.AddConfigPath(".")
		v.SetConfigName(".objstore")
		v.SetConfigType("yaml")
	}

	// Bind environment variables
	v.SetEnvPrefix("OBJECTSTORE")
	v.AutomaticEnv()

	// Read config file if it exists
	if err := v.ReadInConfig(); err != nil {
		// It's okay if config file doesn't exist
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, err
		}
	}

	return v, nil
}

// GetConfigProtected extracts the configuration from Viper into a Config
// struct, holding the backend credentials in locked, zeroized memory. The
// returned Config owns the enclaves; call [Config.Destroy] when it is no longer
// needed.
//
// What this protects, precisely: custody of the credential inside this
// package. It is NOT protection end to end, and callers should not treat it
// as such.
//
//   - Viper hands out credentials as Go strings, which cannot be wiped, so one
//     unprotected copy of each exists between v.GetString and the enclave.
//     That copy is unavoidable without owning the configuration loader.
//   - [Config.Credentials] hands the enclaves straight to the backend's
//     Configure, which copies a credential out only for the call that builds
//     the vendor SDK credential and zeroizes that copy. The SDK keeps its own
//     copy of the string for its lifetime. [Config.Destroy] wipes the enclaves;
//     it cannot reach the SDK's copy.
//
// Between those two boundaries the credential lives only in locked, zeroized
// memory, and is never held as a plain string in a struct for the process
// lifetime.
func GetConfigProtected(v *viper.Viper) (*Config, error) {
	cfg := &Config{
		Backend:        v.GetString("backend"),
		BackendPath:    v.GetString("backend-path"),
		BackendBucket:  v.GetString("backend-bucket"),
		BackendRegion:  v.GetString("backend-region"),
		BackendURL:     v.GetString("backend-url"),
		OutputFormat:   v.GetString("output-format"),
		Server:         v.GetString("server"),
		ServerProtocol: v.GetString("server-protocol"),

		ArchiveVaultName: v.GetString("archive-vault-name"),
		ArchiveRegion:    v.GetString("archive-region"),
	}

	if err := cfg.SetBackendKeyFromString(v.GetString("backend-key")); err != nil {
		return nil, errors.Join(err, cfg.Destroy())
	}
	if err := cfg.SetBackendSecretFromString(v.GetString("backend-secret")); err != nil {
		return nil, errors.Join(err, cfg.Destroy())
	}

	return cfg, nil
}

// SetBackendKeyEnclave sets the backend access key from a locked memory
// enclave. The Config TAKES OWNERSHIP of the enclave; any previously held one
// is destroyed. e is installed whatever the result: the error is the replaced
// enclave's release report.
func (c *Config) SetBackendKeyEnclave(e enclave.ByteAccess) error {
	var err error
	if c.backendKeyEnclave != nil && c.backendKeyEnclave != e {
		err = c.backendKeyEnclave.Destroy()
	}
	c.backendKeyEnclave = e
	return err
}

// SetBackendSecretEnclave sets the backend secret access key from a locked
// memory enclave. The Config TAKES OWNERSHIP of the enclave; any previously
// held one is destroyed. e is installed whatever the result: the error is the
// replaced enclave's release report.
func (c *Config) SetBackendSecretEnclave(e enclave.ByteAccess) error {
	var err error
	if c.backendSecretEnclave != nil && c.backendSecretEnclave != e {
		err = c.backendSecretEnclave.Destroy()
	}
	c.backendSecretEnclave = e
	return err
}

// SetBackendKeyFromString enclaves key, or clears the credential when key is
// empty. The string itself is immutable and cannot be wiped, so the caller's
// copy of it stays in ordinary memory; only the enclave's copy is protected.
func (c *Config) SetBackendKeyFromString(key string) error {
	if key == "" {
		return c.SetBackendKeyEnclave(nil)
	}
	e, err := enclave.NewMemory([]byte(key))
	if err != nil {
		return err
	}
	return c.SetBackendKeyEnclave(e)
}

// SetBackendSecretFromString enclaves secret, or clears the credential when
// secret is empty. The same caveat on string sources applies as for
// SetBackendKeyFromString.
func (c *Config) SetBackendSecretFromString(secret string) error {
	if secret == "" {
		return c.SetBackendSecretEnclave(nil)
	}
	e, err := enclave.NewMemory([]byte(secret))
	if err != nil {
		return err
	}
	return c.SetBackendSecretEnclave(e)
}

// BackendKeyEnclave returns the enclave holding the backend access key, or
// nil when no access key is configured.
func (c *Config) BackendKeyEnclave() enclave.ByteAccess {
	return c.backendKeyEnclave
}

// BackendSecretEnclave returns the enclave holding the backend secret access
// key, or nil when no secret key is configured.
func (c *Config) BackendSecretEnclave() enclave.ByteAccess {
	return c.backendSecretEnclave
}

// Destroy zeroizes the credentials this Config owns. It is idempotent, safe on
// a nil *Config, and safe to defer.
//
// The error joins both enclaves' release reports. The material is wiped
// whatever they say, and a discarded error loses nothing: the next
// [enclave.WipeAll] retries a refused release and reports a corrupt enclave.
func (c *Config) Destroy() error {
	if c == nil {
		return nil
	}
	var keyErr, secretErr error
	if c.backendKeyEnclave != nil {
		keyErr = c.backendKeyEnclave.Destroy()
	}
	c.backendKeyEnclave = nil
	if c.backendSecretEnclave != nil {
		secretErr = c.backendSecretEnclave.Destroy()
	}
	c.backendSecretEnclave = nil
	return errors.Join(keyErr, secretErr)
}

// Credentials returns the backend credentials as protected-memory handles for
// [common.Storage.Configure], plus a release func the caller must call once the
// backend is configured. The handles are the Config's own enclaves, which
// [Config.Destroy] wipes, so the release func has nothing to destroy and
// returns nil. No credential is ever copied into a string or a settings map.
//
// The enclave is the ONLY source of a credential: a destroyed enclave fails
// closed with a [*CredentialUnavailableError]. An enclave can be destroyed
// independently of this call — a rotation or a Config teardown elsewhere — so
// reporting it as not configured would let the backend authenticate with other
// credentials. A credential that is not configured is left nil, so the backend
// uses the SDK's default credential chain.
func (c *Config) Credentials() (common.Credentials, func() error, error) {
	release := func() error { return nil }

	resolve := func(name string, protected enclave.ByteAccess) (enclave.ByteAccess, error) {
		if protected == nil {
			return nil, nil
		}
		if err := protected.WithBytes(func([]byte) error { return nil }); err != nil {
			return nil, &CredentialUnavailableError{Credential: name, Err: err}
		}
		return protected, nil
	}

	key, err := resolve("backend access key", c.backendKeyEnclave)
	if err != nil {
		return common.Credentials{}, release, err
	}
	secret, err := resolve("backend secret key", c.backendSecretEnclave)
	if err != nil {
		return common.Credentials{}, release, err
	}
	return common.Credentials{Key: key, Secret: secret}, release, nil
}

// hasBackendKey reports whether a backend access key is configured, without
// materializing it. An enclave that has been destroyed still counts as
// configured, so that reading it reports the failure.
func (c *Config) hasBackendKey() bool {
	return c.backendKeyEnclave != nil
}

// hasBackendSecret reports whether a backend secret access key is configured,
// without materializing it. Same rule as hasBackendKey.
func (c *Config) hasBackendSecret() bool {
	return c.backendSecretEnclave != nil
}

// maskedBackendKey renders the backend access key for display.
func (c *Config) maskedBackendKey() string {
	return maskEnclave(c.backendKeyEnclave)
}

// maskedBackendSecret renders the backend secret access key for display.
func (c *Config) maskedBackendSecret() string {
	return maskEnclave(c.backendSecretEnclave)
}

// StorageSettings converts Config to the plain settings map of a storage
// backend. It never holds a credential: those travel separately, as the
// protected-memory handles [Config.Credentials] returns, so no credential is
// ever an ordinary Go string that cannot be wiped.
func (c *Config) StorageSettings() map[string]string {
	settings := make(map[string]string)

	// Add non-empty settings
	if c.BackendPath != "" {
		settings["path"] = c.BackendPath
	}
	if c.BackendBucket != "" {
		settings["bucket"] = c.BackendBucket
	}
	if c.BackendRegion != "" {
		settings["region"] = c.BackendRegion
	}
	if c.BackendURL != "" {
		settings["endpoint"] = c.BackendURL
	}

	// Add encryption settings
	if c.EncryptionEnabled {
		settings["encryption_enabled"] = "true"
	}
	if c.EncryptionKeyID != "" {
		settings["encryption_key_id"] = c.EncryptionKeyID
	}
	if c.EncryptionBackend != "" {
		settings["encryption_backend"] = c.EncryptionBackend
	}
	if c.EncryptionBackendPath != "" {
		settings["encryption_backend_path"] = c.EncryptionBackendPath
	}
	if c.EncryptionKMSPath != "" {
		settings["encryption_kms_path"] = c.EncryptionKMSPath
	}

	// For local backend, use persistent lifecycle manager so policies survive across CLI commands
	//nolint:goconst // Using literal for clarity in configuration
	if c.Backend == "local" {
		settings["lifecycleManagerType"] = "persistent"
		settings["lifecyclePolicyFile"] = ".lifecycle-policies.json"
	}

	return settings
}

// GetArchiverSettings returns the settings used to configure the AWS Glacier
// archiver for archive lifecycle policies. The dedicated archive settings
// (archive-vault-name, archive-region) take precedence; when no archive
// region is configured the storage backend region is used instead.
func (c *Config) GetArchiverSettings() map[string]string {
	settings := make(map[string]string)
	if c.ArchiveVaultName != "" {
		settings["vaultName"] = c.ArchiveVaultName
	}
	region := c.ArchiveRegion
	if region == "" {
		region = c.BackendRegion
	}
	if region != "" {
		settings["region"] = region
	}
	return settings
}

// DisplayConfig formats and displays the current configuration.
func DisplayConfig(cfg *Config, format string) string {
	switch format {
	case string(FormatJSON):
		return formatConfigJSON(cfg)
	case "table":
		return formatConfigTable(cfg)
	default:
		return formatConfigText(cfg)
	}
}

func formatConfigText(cfg *Config) string {
	var result string
	result += fmt.Sprintf("Backend: %s\n", cfg.Backend)
	if cfg.BackendPath != "" {
		result += fmt.Sprintf("Backend Path: %s\n", cfg.BackendPath)
	}
	if cfg.BackendBucket != "" {
		result += fmt.Sprintf("Backend Bucket: %s\n", cfg.BackendBucket)
	}
	if cfg.BackendRegion != "" {
		result += fmt.Sprintf("Backend Region: %s\n", cfg.BackendRegion)
	}
	if cfg.BackendURL != "" {
		result += fmt.Sprintf("Backend URL: %s\n", cfg.BackendURL)
	}
	if cfg.hasBackendKey() {
		result += fmt.Sprintf("Backend Key: %s\n", cfg.maskedBackendKey())
	}
	if cfg.hasBackendSecret() {
		result += fmt.Sprintf("Backend Secret: %s\n", cfg.maskedBackendSecret())
	}
	result += fmt.Sprintf("Output Format: %s\n", cfg.OutputFormat)
	return result
}

func formatConfigTable(cfg *Config) string {
	var result string
	result += "┌──────────────────┬────────────────────────────────────────┐\n"
	result += "│ Setting          │ Value                                  │\n"
	result += "├──────────────────┼────────────────────────────────────────┤\n"
	result += fmt.Sprintf("│ %-16s │ %-38s │\n", "Backend", cfg.Backend)
	if cfg.BackendPath != "" {
		result += fmt.Sprintf("│ %-16s │ %-38s │\n", "Backend Path", truncate(cfg.BackendPath, 38))
	}
	if cfg.BackendBucket != "" {
		result += fmt.Sprintf("│ %-16s │ %-38s │\n", "Backend Bucket", truncate(cfg.BackendBucket, 38))
	}
	if cfg.BackendRegion != "" {
		result += fmt.Sprintf("│ %-16s │ %-38s │\n", "Backend Region", cfg.BackendRegion)
	}
	if cfg.BackendURL != "" {
		result += fmt.Sprintf("│ %-16s │ %-38s │\n", "Backend URL", truncate(cfg.BackendURL, 38))
	}
	if cfg.hasBackendKey() {
		result += fmt.Sprintf("│ %-16s │ %-38s │\n", "Backend Key", cfg.maskedBackendKey())
	}
	if cfg.hasBackendSecret() {
		result += fmt.Sprintf("│ %-16s │ %-38s │\n", "Backend Secret", cfg.maskedBackendSecret())
	}
	result += fmt.Sprintf("│ %-16s │ %-38s │\n", "Output Format", cfg.OutputFormat)
	result += "└──────────────────┴────────────────────────────────────────┘\n"
	return result
}

func formatConfigJSON(cfg *Config) string {
	result := "{\n"
	result += fmt.Sprintf("  \"backend\": %q,\n", cfg.Backend)
	if cfg.BackendPath != "" {
		result += fmt.Sprintf("  \"backend_path\": %q,\n", cfg.BackendPath)
	}
	if cfg.BackendBucket != "" {
		result += fmt.Sprintf("  \"backend_bucket\": %q,\n", cfg.BackendBucket)
	}
	if cfg.BackendRegion != "" {
		result += fmt.Sprintf("  \"backend_region\": %q,\n", cfg.BackendRegion)
	}
	if cfg.BackendURL != "" {
		result += fmt.Sprintf("  \"backend_url\": %q,\n", cfg.BackendURL)
	}
	if cfg.hasBackendKey() {
		result += fmt.Sprintf("  \"backend_key\": %q,\n", cfg.maskedBackendKey())
	}
	if cfg.hasBackendSecret() {
		result += fmt.Sprintf("  \"backend_secret\": %q,\n", cfg.maskedBackendSecret())
	}
	result += fmt.Sprintf("  \"output_format\": %q\n", cfg.OutputFormat)
	result += "}\n"
	return result
}

// maskEnclave masks material held in a locked enclave for display. Only the
// first four bytes, which the output shows, are copied out, so displaying a
// credential never materializes the whole of it in unprotected memory. The
// copy is taken through WithBytes, so a concurrent Destroy waits rather than
// unmapping the pages mid-read. A destroyed enclave masks completely.
func maskEnclave(e enclave.ByteAccess) string {
	masked := "****"
	if e == nil {
		return masked
	}
	if err := e.WithBytes(func(b []byte) error {
		if len(b) >= 5 {
			masked = string(b[:4]) + "****"
		}
		return nil
	}); err != nil {
		return "****"
	}
	return masked
}

// truncate truncates a string to maxLen characters.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

// ValidateConfig validates the configuration for the given backend.
func ValidateConfig(cfg *Config) error {
	switch cfg.Backend {
	case "local":
		if cfg.BackendPath == "" {
			return ErrBackendPathRequired
		}
		// Expand path if it contains ~
		if strings.HasPrefix(cfg.BackendPath, "~") {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			cfg.BackendPath = filepath.Join(home, cfg.BackendPath[1:])
		}
	case "s3":
		if cfg.BackendBucket == "" {
			return ErrBackendBucketRequired
		}
		if cfg.BackendRegion == "" {
			return ErrBackendRegionRequired
		}
	case "gcs":
		if cfg.BackendBucket == "" {
			return ErrBackendBucketRequired
		}
	case "azure":
		if cfg.BackendBucket == "" {
			return ErrBackendBucketRequired
		}
	default:
		return ErrUnsupportedBackend
	}

	// Validate output format
	if cfg.OutputFormat != "text" && cfg.OutputFormat != "json" && cfg.OutputFormat != "table" {
		return ErrUnsupportedOutputFormat
	}

	return nil
}
