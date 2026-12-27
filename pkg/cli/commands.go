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
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/cli/client"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/version"
)

const (
	// BackendLocal represents the local filesystem backend type
	BackendLocal = "local"
)

// CommandContext holds the context for executing commands.
type CommandContext struct {
	Storage common.Storage
	Client  client.Client
	Config  *Config
}

// NewCommandContext creates a new command context from the configuration.
func NewCommandContext(cfg *Config) (*CommandContext, error) {
	// Validate configuration
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}

	ctx := &CommandContext{
		Config: cfg,
	}

	// Check if using remote server
	if cfg.Server != "" {
		// Create remote client
		clientConfig := &client.Config{
			ServerURL: cfg.Server,
			Protocol:  cfg.ServerProtocol,
		}
		remoteClient, err := client.NewClient(clientConfig)
		if err != nil {
			return nil, fmt.Errorf("failed to create remote client: %w", err)
		}
		ctx.Client = remoteClient
	} else {
		// Create local storage backend
		creds, release, err := cfg.Credentials()
		if err != nil {
			return nil, err
		}
		storage, err := factory.NewStorage(cfg.Backend, cfg.StorageSettings(), creds)
		err = errors.Join(err, release())
		if err != nil {
			return nil, err
		}
		ctx.Storage = storage
	}

	return ctx, nil
}

// Close closes the command context and cleans up resources.
func (ctx *CommandContext) Close() error {
	if ctx.Client != nil {
		return ctx.Client.Close()
	}
	// Storage backends don't currently have a Close method
	// but we provide this for future extensibility
	return nil
}

// PutCommand uploads a file to the object store.
// If filePath is empty or "-", reads from stdin.
func (ctx *CommandContext) PutCommand(key, filePath string) error {
	return ctx.PutCommandWithMetadata(key, filePath, "", "", nil)
}

// PutCommandWithMetadata uploads a file to the object store with custom metadata.
// If filePath is empty or "-", reads from stdin.
func (ctx *CommandContext) PutCommandWithMetadata(key, filePath, contentType, contentEncoding string, customFields map[string]string) error {
	var reader io.Reader
	var metadata *common.Metadata

	// Determine input source
	if filePath == "" || filePath == "-" {
		// Read from stdin
		reader = os.Stdin
		metadata = &common.Metadata{
			Size: 0, // Size unknown when reading from stdin
		}
	} else {
		// Open the file
		file, err := os.Open(filePath) // #nosec G304 -- User-provided path for CLI file operations, intended behavior
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()

		// Get file info for metadata
		fileInfo, err := file.Stat()
		if err != nil {
			return err
		}

		reader = file
		metadata = &common.Metadata{
			Size: fileInfo.Size(),
		}
	}

	// Add custom metadata if provided
	if contentType != "" {
		metadata.ContentType = contentType
	}
	if contentEncoding != "" {
		metadata.ContentEncoding = contentEncoding
	}
	if len(customFields) > 0 {
		if metadata.Custom == nil {
			metadata.Custom = make(map[string]string)
		}
		for k, v := range customFields {
			metadata.Custom[k] = v
		}
	}

	// Upload the data
	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		return ctx.Client.Put(ctxBg, key, reader, metadata)
	}

	// Use local storage
	if err := ctx.Storage.PutWithMetadata(ctxBg, key, reader, metadata); err != nil {
		return err
	}

	return nil
}

// GetCommand downloads a file from the object store.
func (ctx *CommandContext) GetCommand(key, outputPath string) error {
	ctxBg := context.Background()

	var reader io.ReadCloser
	var err error

	// Retrieve the object
	if ctx.Client != nil {
		// Use remote client
		reader, _, err = ctx.Client.Get(ctxBg, key)
		if err != nil {
			return err
		}
	} else {
		// Use local storage
		reader, err = ctx.Storage.GetWithContext(ctxBg, key)
		if err != nil {
			return err
		}
	}
	defer func() { _ = reader.Close() }()

	// Determine output destination
	var writer io.Writer
	if outputPath == "" || outputPath == "-" {
		// Write to stdout
		writer = os.Stdout
	} else {
		// Write to file
		file, err := os.Create(outputPath) // #nosec G304 -- User-provided path for CLI file operations, intended behavior
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		writer = file
	}

	// Copy the data
	if _, err := io.Copy(writer, reader); err != nil {
		return err
	}

	return nil
}

// DeleteCommand deletes an object from the object store.
func (ctx *CommandContext) DeleteCommand(key string) error {
	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		return ctx.Client.Delete(ctxBg, key)
	}

	// Delete the object using local storage
	if err := ctx.Storage.DeleteWithContext(ctxBg, key); err != nil {
		return err
	}

	return nil
}

// ListCommand lists objects in the object store with the given prefix.
func (ctx *CommandContext) ListCommand(prefix string) ([]ObjectInfo, error) {
	ctxBg := context.Background()

	// List objects
	opts := &common.ListOptions{
		Prefix: prefix,
	}

	var result *common.ListResult
	var err error

	if ctx.Client != nil {
		// Use remote client
		result, err = ctx.Client.List(ctxBg, opts)
	} else {
		// Use local storage
		result, err = ctx.Storage.ListWithOptions(ctxBg, opts)
	}

	if err != nil {
		return nil, err
	}

	return ConvertListResultToObjectInfo(result), nil
}

// ExistsCommand checks if an object exists in the object store.
func (ctx *CommandContext) ExistsCommand(key string) (bool, error) {
	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		return ctx.Client.Exists(ctxBg, key)
	}

	// Check if object exists using local storage
	exists, err := ctx.Storage.Exists(ctxBg, key)
	if err != nil {
		return false, err
	}

	return exists, nil
}

// ConfigCommand returns the current configuration.
func (ctx *CommandContext) ConfigCommand() *Config {
	return ctx.Config
}

// ArchiveCommand archives an object to archival storage.
// Uses the current backend settings for the destination.
func (ctx *CommandContext) ArchiveCommand(key, destinationBackend string) error {
	return ctx.ArchiveCommandWithSettings(key, destinationBackend, ctx.Config.StorageSettings())
}

// ArchiveCommandWithSettings archives an object to archival storage with custom settings.
// This allows specifying different paths/buckets for the archive destination.
func (ctx *CommandContext) ArchiveCommandWithSettings(key, destinationBackend string, destinationSettings map[string]string) (retErr error) {
	// If no custom settings provided, use the backend settings and credentials
	var creds common.Credentials
	if len(destinationSettings) == 0 {
		destinationSettings = ctx.Config.StorageSettings()
		if ctx.Client == nil {
			var release func() error
			var err error
			creds, release, err = ctx.Config.Credentials()
			if err != nil {
				return err
			}
			defer func() { retErr = errors.Join(retErr, release()) }()
		}
	}

	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		return ctx.Client.Archive(ctxBg, key, destinationBackend, destinationSettings)
	}

	// Create archiver with custom settings
	archiver, err := factory.NewArchiver(destinationBackend, destinationSettings, creds)
	if err != nil {
		return err
	}

	// Archive the object using local storage
	if err := ctx.Storage.Archive(key, archiver); err != nil {
		return err
	}

	return nil
}

// AddPolicyCommand adds a lifecycle policy.
//
// In server mode the policy is forwarded as-is; the server configures the
// archive destination from its own settings. In local mode the "archive"
// action uses the AWS Glacier archiver as the destination, configured from
// the dedicated archive settings (archive-vault-name, archive-region) with
// the storage backend region as the region fallback. See newPolicyArchiver
// for the validation rules.
func (ctx *CommandContext) AddPolicyCommand(id, prefix, retentionDays, action string) error {
	days, err := strconv.ParseInt(retentionDays, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid retention-days: %w", err)
	}
	retention, err := lifecycle.RetentionFromDays(days)
	if err != nil {
		return fmt.Errorf("invalid retention-days %q: %w", retentionDays, err)
	}

	policy := common.LifecyclePolicy{
		ID:        id,
		Prefix:    prefix,
		Retention: retention,
		Action:    action,
	}

	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client. The archive destination is configured
		// server-side, so no archiver is constructed here.
		return ctx.Client.AddPolicy(ctxBg, policy)
	}

	// Local archive policies need a destination archiver.
	if action == "archive" {
		archiver, err := ctx.newPolicyArchiver()
		if err != nil {
			return err
		}
		policy.Destination = archiver
	}

	// Add the policy using local storage
	if err := ctx.Storage.AddPolicy(policy); err != nil {
		return err
	}

	return nil
}

// newPolicyArchiver creates the AWS Glacier archiver used as the destination
// for archive lifecycle policies in local mode. It validates the runtime and
// configuration up front so misconfiguration surfaces as a clear error when
// the policy is added rather than an obscure failure when it is applied:
// the glacier archiver must be compiled into the binary (build tag
// "glacier") and a vault name must be configured via archive-vault-name.
func (ctx *CommandContext) newPolicyArchiver() (common.Archiver, error) {
	if !factory.IsArchiverRegistered("glacier") {
		return nil, ErrGlacierArchiverUnavailable
	}
	settings := ctx.Config.GetArchiverSettings()
	if settings["vaultName"] == "" {
		return nil, ErrArchiveVaultRequired
	}
	return factory.NewArchiver("glacier", settings, common.Credentials{})
}

// RemovePolicyCommand removes a lifecycle policy.
func (ctx *CommandContext) RemovePolicyCommand(id string) error {
	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		return ctx.Client.RemovePolicy(ctxBg, id)
	}

	// Remove policy using local storage
	if err := ctx.Storage.RemovePolicy(id); err != nil {
		return err
	}

	return nil
}

// ListPoliciesCommand lists all lifecycle policies.
func (ctx *CommandContext) ListPoliciesCommand() ([]common.LifecyclePolicy, error) {
	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		return ctx.Client.GetPolicies(ctxBg)
	}

	// List policies using local storage
	policies, err := ctx.Storage.GetPolicies()
	if err != nil {
		return nil, err
	}

	return policies, nil
}

// ApplyPoliciesCommand applies all lifecycle policies now.
func (ctx *CommandContext) ApplyPoliciesCommand() error {
	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		_, _, err := ctx.Client.ApplyPolicies(ctxBg)
		return err
	}

	// Get all policies
	policies, err := ctx.Storage.GetPolicies()
	if err != nil {
		return err
	}

	if len(policies) == 0 {
		return nil // No policies to apply
	}

	// Apply policies based on backend type
	switch ctx.Config.Backend {
	case BackendLocal:
		// For local backend, we can apply policies directly
		return ctx.applyLocalPolicies(policies)
	default:
		// For cloud backends, policies are managed by the cloud provider
		return fmt.Errorf("%w: %s", ErrPolicyManagedByProvider, ctx.Config.Backend)
	}
}

// localPoliciesPageSize is the page size applyLocalPolicies lists with. Tests
// lower it.
var localPoliciesPageSize = 1000

// applyLocalPolicies applies lifecycle policies to local storage. It deletes
// and archives only the revision it listed, so an object a server replaces
// meanwhile stays. A policy whose action the storage cannot do that way, for
// want of common.ConditionalDeleter or common.ConditionalArchiver, is left out
// before the listing. So is an archive policy without a destination, which the
// policy file does not keep. A policy whose action answers
// common.ErrNotSupported, such as an archive to a destination that cannot be
// read back, ends there. The error names all of them and wraps
// common.ErrNotSupported. An action that answers common.ErrUnavailable, or a
// policy that cannot be looked up again, stops the pass, which returns that
// error.
//
// The pass goes through every page of the listing and acts on the objects of a
// page before it lists the next one. Only the object a continuation token names
// waits until the next page is read, since a backend may look that key up to
// resume. A policy that ended or was removed stays so on later pages. A listing
// that does not advance returns objstore.ErrListingStalled, and the page that
// shows it is not acted on.
func (ctx *CommandContext) applyLocalPolicies(policies []common.LifecyclePolicy) error {
	ctxBg := context.Background()

	_, deletes := ctx.Storage.(common.ConditionalDeleter)
	_, archives := ctx.Storage.(common.ConditionalArchiver)
	var applicable []common.LifecyclePolicy
	var leftOut []string
	for _, policy := range common.EnforceablePolicies(ctxBg, policies) {
		if (policy.Action == "delete" && !deletes) ||
			(policy.Action == "archive" && (!archives || policy.Destination == nil)) {
			leftOut = append(leftOut, policy.ID)
			continue
		}
		applicable = append(applicable, policy)
	}
	if len(applicable) == 0 {
		return ctx.leftOutError(leftOut)
	}

	var held []*common.ObjectInfo // the object the last continuation token names
	opts := &common.ListOptions{MaxResults: localPoliciesPageSize}
	tokens := make(map[string]bool)
	for {
		page, err := ctx.Storage.ListWithOptions(ctxBg, opts)
		if err != nil {
			return errors.Join(err, ctx.leftOutError(leftOut))
		}
		// A truncated page that does not advance would loop forever or, if the
		// pass stopped there without an error, leave the rest unseen.
		if page.Truncated && (page.NextToken == "" || tokens[page.NextToken]) {
			return errors.Join(fmt.Errorf("%w: listing backend %q reported a truncated page without a new continuation token",
				objstore.ErrListingStalled, ctx.Config.Backend), ctx.leftOutError(leftOut))
		}
		objects := slices.Concat(held, page.Objects)
		held = nil
		if page.Truncated {
			// A backend that resumes by looking up the token's key would
			// start again from the first object if that key were gone.
			cut := len(objects)
			for cut > 0 && objects[cut-1].Key == page.NextToken {
				cut--
			}
			objects, held = objects[:cut], slices.Clone(objects[cut:])
		}

		// A policy that ended or was removed is not in the next page's list.
		var active []common.LifecyclePolicy
		for _, policy := range applicable {
			stays, err := ctx.applyLocalPolicy(ctxBg, &policy, objects)
			switch {
			case err == nil:
				if stays {
					active = append(active, policy)
				}
			case errors.Is(err, common.ErrNotSupported) && !errors.Is(err, common.ErrUnavailable):
				leftOut = append(leftOut, policy.ID)
			default:
				return errors.Join(err, ctx.leftOutError(leftOut))
			}
		}
		applicable = active
		if !page.Truncated || len(applicable) == 0 {
			return ctx.leftOutError(leftOut)
		}
		tokens[page.NextToken] = true
		opts = &common.ListOptions{MaxResults: localPoliciesPageSize, ContinueFrom: page.NextToken}
	}
}

// applyLocalPolicy applies one policy to the objects of a page. Before each
// action it looks the policy up again: one that was removed ends there, which
// the result false reports, and one that was changed acts as it is now, for
// which policy is updated. An action that fails is printed and the next
// object follows, but three errors end the policy and are returned:
// common.ErrNotSupported, which every other object would get too, and
// common.ErrUnavailable and that of a failed lookup, after which the whole pass
// stops.
func (ctx *CommandContext) applyLocalPolicy(c context.Context, policy *common.LifecyclePolicy, objects []*common.ObjectInfo) (bool, error) {
	for _, obj := range objects {
		if !policyDue(policy, obj) || !ctx.ageConfirmed(c, obj) {
			continue
		}
		current, held, err := ctx.currentPolicy(c, policy)
		if err != nil {
			return false, fmt.Errorf("lifecycle pass stopped, policy %q cannot be read again: %w", policy.ID, err)
		}
		if !held {
			return false, nil
		}
		*policy = current
		if !policyDue(policy, obj) {
			continue
		}

		err = ctx.actIfUnmodified(c, policy, obj)
		switch {
		case err == nil, errors.Is(err, common.ErrObjectChanged), errors.Is(err, common.ErrKeyNotFound):
			// Done, or replaced or removed since the listing
		case errors.Is(err, common.ErrUnavailable):
			return false, fmt.Errorf("lifecycle pass stopped at %s of %q: %w", policy.Action, obj.Key, err)
		case errors.Is(err, common.ErrNotSupported):
			return false, err
		default:
			// Log error but continue with other objects
			verb := "deleting"
			if policy.Action == "archive" {
				verb = "archiving"
			}
			fmt.Fprintf(os.Stderr, "Error %s %s: %v\n", verb, obj.Key, err)
		}
	}
	return true, nil
}

// policyDue reports whether obj matches the policy's prefix and is older than
// its retention. An object listed without metadata has no known age.
func policyDue(policy *common.LifecyclePolicy, obj *common.ObjectInfo) bool {
	return obj.Metadata != nil && strings.HasPrefix(obj.Key, policy.Prefix) &&
		time.Since(obj.Metadata.LastModified) > policy.Retention
}

// currentPolicy returns the policy with the ID of policy as the storage holds
// it now, and false when there is none that a pass may apply. A storage that
// cannot look a policy up again gives policy itself.
func (ctx *CommandContext) currentPolicy(c context.Context, policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error) {
	reader, ok := ctx.Storage.(interface {
		CurrentPolicy(policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error)
	})
	if !ok {
		return *policy, true, nil
	}
	current, held, err := reader.CurrentPolicy(policy)
	if err != nil || held {
		return current, held, err
	}
	// CurrentPolicy answers false for a changed policy as for a removed one.
	policies, err := ctx.Storage.GetPolicies()
	if err != nil {
		return common.LifecyclePolicy{}, false, err
	}
	for i := range policies {
		if policies[i].ID != policy.ID {
			continue
		}
		if enforceable := common.EnforceablePolicies(c, policies[i:i+1]); len(enforceable) == 1 {
			return enforceable[0], true, nil
		}
	}
	return common.LifecyclePolicy{}, false, nil
}

// actIfUnmodified deletes or archives obj only while it is the revision
// listed. An archive policy without a destination gets common.ErrNotSupported.
func (ctx *CommandContext) actIfUnmodified(c context.Context, policy *common.LifecyclePolicy, obj *common.ObjectInfo) error {
	switch policy.Action {
	case "delete":
		deleter, ok := ctx.Storage.(common.ConditionalDeleter)
		if !ok {
			return common.ErrNotSupported
		}
		return deleter.DeleteIfUnmodified(c, obj.Key, obj.Metadata.LastModified)
	case "archive":
		archiver, ok := ctx.Storage.(common.ConditionalArchiver)
		if !ok || policy.Destination == nil {
			return common.ErrNotSupported
		}
		return archiver.ArchiveIfUnmodified(c, obj.Key, obj.Metadata.LastModified, policy.Destination)
	}
	return nil
}

// leftOutError names the policies a pass did not apply. It is nil when there
// are none, and otherwise wraps common.ErrNotSupported.
func (ctx *CommandContext) leftOutError(policyIDs []string) error {
	if len(policyIDs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: backend %q cannot delete, or archive with a verified copy, only the revision listed, or an archive has no destination, so these lifecycle policies were not applied: %q",
		common.ErrNotSupported, ctx.Config.Backend, policyIDs)
}

// ageConfirmed reports whether obj still has the age the listing showed. Local
// storage lists an object with an unreadable metadata sidecar by its file's
// modification time, which is not its age: such an object is left alone.
func (ctx *CommandContext) ageConfirmed(c context.Context, obj *common.ObjectInfo) bool {
	store, ok := ctx.Storage.(interface {
		ObservedMetadata(ctx context.Context, key string) (*common.Metadata, error)
	})
	if !ok {
		return true
	}
	current, err := store.ObservedMetadata(c, obj.Key)
	if errors.Is(err, common.ErrKeyNotFound) {
		return false // Deleted by an earlier policy
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Skipping %s, its age is unknown: %v\n", obj.Key, err)
		return false
	}
	return current.LastModified.Equal(obj.Metadata.LastModified)
}

// GetMetadataCommand retrieves metadata for an object.
func (ctx *CommandContext) GetMetadataCommand(key string) (*common.Metadata, error) {
	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		return ctx.Client.GetMetadata(ctxBg, key)
	}

	// Get metadata using local storage
	metadata, err := ctx.Storage.GetMetadata(ctxBg, key)
	if err != nil {
		return nil, err
	}

	return metadata, nil
}

// UpdateMetadataCommand updates metadata for an existing object.
func (ctx *CommandContext) UpdateMetadataCommand(key, contentType, contentEncoding string, custom map[string]string) error {
	ctxBg := context.Background()

	// Build metadata object
	metadata := &common.Metadata{
		ContentType:     contentType,
		ContentEncoding: contentEncoding,
		Custom:          custom,
	}

	if ctx.Client != nil {
		// Use remote client
		return ctx.Client.UpdateMetadata(ctxBg, key, metadata)
	}

	// Update metadata using local storage
	if err := ctx.Storage.UpdateMetadata(ctxBg, key, metadata); err != nil {
		return err
	}

	return nil
}

// HealthCommand performs a health check on the storage backend.
func (ctx *CommandContext) HealthCommand() (map[string]any, error) {
	ctxBg := context.Background()

	if ctx.Client != nil {
		// Use remote client
		if err := ctx.Client.Health(ctxBg); err != nil {
			return map[string]any{
				"status": "unhealthy",
				"error":  err.Error(),
			}, err
		}
		return map[string]any{
			"status":   "healthy",
			"version":  version.Get(),
			"mode":     "remote",
			"server":   ctx.Config.Server,
			"protocol": ctx.Config.ServerProtocol,
		}, nil
	}

	// Local health check
	result := map[string]any{
		"status":  "healthy",
		"version": version.Get(),
		"mode":    BackendLocal,
		"backend": ctx.Config.Backend,
	}

	return result, nil
}
