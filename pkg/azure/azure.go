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

//go:build azureblob

//nolint:gocritic,staticcheck // Style suggestions not critical for Azure storage implementation

package azure

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
	"github.com/Azure/azure-storage-blob-go/azblob"
)

// ManagementPoliciesClient is an interface for Azure lifecycle management operations
type ManagementPoliciesClient interface {
	Get(ctx context.Context, resourceGroupName string, accountName string, managementPolicyName armstorage.ManagementPolicyName, options *armstorage.ManagementPoliciesClientGetOptions) (armstorage.ManagementPoliciesClientGetResponse, error)
	CreateOrUpdate(ctx context.Context, resourceGroupName string, accountName string, managementPolicyName armstorage.ManagementPolicyName, properties armstorage.ManagementPolicy, options *armstorage.ManagementPoliciesClientCreateOrUpdateOptions) (armstorage.ManagementPoliciesClientCreateOrUpdateResponse, error)
	Delete(ctx context.Context, resourceGroupName string, accountName string, managementPolicyName armstorage.ManagementPolicyName, options *armstorage.ManagementPoliciesClientDeleteOptions) (armstorage.ManagementPoliciesClientDeleteResponse, error)
}

// BlobProperties holds the blob property values needed to build a common.Metadata.
type BlobProperties struct {
	Size            int64
	ContentType     string
	ContentEncoding string
	LastModified    time.Time
	ETag            string
	Metadata        map[string]string
}

// Small internal interfaces for testability without network.
// blobMetadataAPI is a BlobAPI that also stores a blob's headers and
// metadata in the upload that creates it, and reads a blob together with the
// properties of the same response. The SDK-backed blob implements it; the
// exported BlobAPI stays as it was, and a BlobAPI without these methods gets
// the fallbacks in uploadWithMetadata and readWithProperties (#243).
type blobMetadataAPI interface {
	BlobAPI
	// UploadWithMetadata uploads r as the blob's content with these HTTP
	// headers and metadata, in the upload that creates the blob.
	UploadWithMetadata(ctx context.Context, r io.Reader, headers azblob.BlobHTTPHeaders, metadata map[string]string) error
	// NewReaderWithProperties downloads the blob once and returns its body
	// with the properties of the same response: both describe one version.
	NewReaderWithProperties(ctx context.Context) (io.ReadCloser, *BlobProperties, error)
}

// errNoAtomicMetadataUpload reports a BlobAPI that cannot store headers or
// metadata in the upload that creates the blob.
var errNoAtomicMetadataUpload = fmt.Errorf("azure: blob API cannot upload headers and metadata with the data: %w", common.ErrNotSupported)

// uploadWithMetadata uploads r with headers and metadata in one upload. A
// BlobAPI without UploadWithMetadata uploads plain data only: storing the
// metadata in a second call could pair the data with another version's
// encryption metadata.
func uploadWithMetadata(ctx context.Context, b BlobAPI, r io.Reader, headers azblob.BlobHTTPHeaders, metadata map[string]string) error {
	if m, ok := b.(blobMetadataAPI); ok {
		return m.UploadWithMetadata(ctx, r, headers, metadata)
	}
	if len(metadata) > 0 || headers.ContentType != "" || headers.ContentEncoding != "" {
		return errNoAtomicMetadataUpload
	}
	return b.UploadFromReader(ctx, r)
}

// readWithProperties returns the blob's body and its properties. A BlobAPI
// without NewReaderWithProperties reads the properties in a second call.
func readWithProperties(ctx context.Context, b BlobAPI) (io.ReadCloser, *BlobProperties, error) {
	if m, ok := b.(blobMetadataAPI); ok {
		return m.NewReaderWithProperties(ctx)
	}
	rc, err := b.NewReader(ctx)
	if err != nil {
		return nil, nil, err
	}
	props, err := b.GetProperties(ctx)
	if err != nil {
		_ = rc.Close()
		return nil, nil, err
	}
	return rc, props, nil
}

type BlobAPI interface {
	UploadFromReader(ctx context.Context, r io.Reader) error
	NewReader(ctx context.Context) (io.ReadCloser, error)
	Delete(ctx context.Context) error
	GetProperties(ctx context.Context) (*BlobProperties, error)
	SetMetadata(ctx context.Context, metadata map[string]string) error
	SetHTTPHeaders(ctx context.Context, headers azblob.BlobHTTPHeaders) error
}

type ContainerAPI interface {
	NewBlockBlob(name string) BlobAPI
	ListBlobsFlat(ctx context.Context, prefix string) ([]string, error)
}

type containerWrapper struct{ azblob.ContainerURL }
type blobWrapper struct{ azblob.BlockBlobURL }

// Constants
const (
	actionDelete  = "delete"
	actionArchive = "archive"
)

// Error variables
var (
	ErrLifecycleNotAvailable = fmt.Errorf("lifecycle management not available: subscriptionID and resourceGroup required in configuration")
)

// Function variables to enable unit testing without real network I/O.
var (
	azureUploadFn = func(ctx context.Context, r io.Reader, b azblob.BlockBlobURL) error {
		_, err := azblob.UploadStreamToBlockBlob(ctx, r, b, azblob.UploadStreamToBlockBlobOptions{})
		return err
	}
	azureDownloadFn = func(ctx context.Context, b azblob.BlockBlobURL) (io.ReadCloser, error) {
		resp, err := b.Download(ctx, 0, azblob.CountToEnd, azblob.BlobAccessConditions{}, false, azblob.ClientProvidedKeyOptions{})
		if err != nil {
			return nil, err
		}
		return resp.Body(azblob.RetryReaderOptions{}), nil
	}
	azureUploadWithMetadataFn = func(ctx context.Context, r io.Reader, b azblob.BlockBlobURL, headers azblob.BlobHTTPHeaders, metadata map[string]string) error {
		_, err := azblob.UploadStreamToBlockBlob(ctx, r, b, azblob.UploadStreamToBlockBlobOptions{
			BlobHTTPHeaders: headers,
			Metadata:        azblob.Metadata(metadata),
		})
		return err
	}
	azureDownloadWithPropertiesFn = func(ctx context.Context, b azblob.BlockBlobURL) (io.ReadCloser, *BlobProperties, error) {
		resp, err := b.Download(ctx, 0, azblob.CountToEnd, azblob.BlobAccessConditions{}, false, azblob.ClientProvidedKeyOptions{})
		if err != nil {
			return nil, nil, err
		}
		props := &BlobProperties{
			Size:            resp.ContentLength(),
			ContentType:     resp.ContentType(),
			ContentEncoding: resp.ContentEncoding(),
			LastModified:    resp.LastModified(),
			ETag:            string(resp.ETag()),
			Metadata:        resp.NewMetadata(),
		}
		return resp.Body(azblob.RetryReaderOptions{}), props, nil
	}
	azureDeleteFn = func(ctx context.Context, b azblob.BlockBlobURL) error {
		_, err := b.Delete(ctx, azblob.DeleteSnapshotsOptionNone, azblob.BlobAccessConditions{})
		return err
	}
	azureGetPropertiesFn = func(ctx context.Context, b azblob.BlockBlobURL) (*BlobProperties, error) {
		resp, err := b.GetProperties(ctx, azblob.BlobAccessConditions{}, azblob.ClientProvidedKeyOptions{})
		if err != nil {
			return nil, err
		}
		return &BlobProperties{
			Size:            resp.ContentLength(),
			ContentType:     resp.ContentType(),
			ContentEncoding: resp.ContentEncoding(),
			LastModified:    resp.LastModified(),
			ETag:            string(resp.ETag()),
			Metadata:        resp.NewMetadata(),
		}, nil
	}
	azureSetMetadataFn = func(ctx context.Context, b azblob.BlockBlobURL, metadata map[string]string) error {
		_, err := b.SetMetadata(ctx, azblob.Metadata(metadata), azblob.BlobAccessConditions{}, azblob.ClientProvidedKeyOptions{})
		return err
	}
	azureSetHTTPHeadersFn = func(ctx context.Context, b azblob.BlockBlobURL, headers azblob.BlobHTTPHeaders) error {
		_, err := b.SetHTTPHeaders(ctx, headers, azblob.BlobAccessConditions{})
		return err
	}
	azureListFn = func(ctx context.Context, c azblob.ContainerURL, prefix string) ([]string, error) {
		// Pre-allocate with reasonable capacity to reduce allocations
		keys := make([]string, 0, 100)
		marker := azblob.Marker{}

		for marker.NotDone() {
			listBlob, err := c.ListBlobsFlatSegment(ctx, marker, azblob.ListBlobsSegmentOptions{
				Prefix: prefix,
			})
			if err != nil {
				return nil, err
			}

			for _, blob := range listBlob.Segment.BlobItems {
				keys = append(keys, blob.Name)
			}

			marker = listBlob.NextMarker
		}

		return keys, nil
	}
)

func (c containerWrapper) NewBlockBlob(name string) BlobAPI {
	return blobWrapper{c.ContainerURL.NewBlockBlobURL(name)}
}

func (c containerWrapper) ListBlobsFlat(ctx context.Context, prefix string) ([]string, error) {
	return azureListFn(ctx, c.ContainerURL, prefix)
}

func (b blobWrapper) UploadFromReader(ctx context.Context, r io.Reader) error {
	return azureUploadFn(ctx, r, b.BlockBlobURL)
}
func (b blobWrapper) UploadWithMetadata(ctx context.Context, r io.Reader, headers azblob.BlobHTTPHeaders, metadata map[string]string) error {
	return azureUploadWithMetadataFn(ctx, r, b.BlockBlobURL, headers, metadata)
}
func (b blobWrapper) NewReader(ctx context.Context) (io.ReadCloser, error) {
	return azureDownloadFn(ctx, b.BlockBlobURL)
}
func (b blobWrapper) NewReaderWithProperties(ctx context.Context) (io.ReadCloser, *BlobProperties, error) {
	return azureDownloadWithPropertiesFn(ctx, b.BlockBlobURL)
}
func (b blobWrapper) Delete(ctx context.Context) error {
	return azureDeleteFn(ctx, b.BlockBlobURL)
}
func (b blobWrapper) GetProperties(ctx context.Context) (*BlobProperties, error) {
	return azureGetPropertiesFn(ctx, b.BlockBlobURL)
}
func (b blobWrapper) SetMetadata(ctx context.Context, metadata map[string]string) error {
	return azureSetMetadataFn(ctx, b.BlockBlobURL, metadata)
}
func (b blobWrapper) SetHTTPHeaders(ctx context.Context, headers azblob.BlobHTTPHeaders) error {
	return azureSetHTTPHeadersFn(ctx, b.BlockBlobURL, headers)
}

// Azure is a storage backend that stores files in Azure Blob Storage.
type Azure struct {
	container ContainerAPI
	// For testing purposes, allow injecting a pre-configured ContainerURL
	TestContainerURL azblob.ContainerURL
	// Management plane client for lifecycle policies (optional)
	mgmtClient     ManagementPoliciesClient
	subscriptionID string
	resourceGroup  string
	accountName    string
	containerName  string
	// account manages the containers of the account; nil when the backend
	// was injected a container and cannot reach the account.
	account accountAPI
	// sharedKey signs the read access that the service needs to stage a block
	// from a blob; nil when the backend was injected a container.
	sharedKey          *azblob.SharedKeyCredential
	multipartExpiry    time.Duration
	policiesMutex      sync.RWMutex
	replicationManager common.ReplicationManager
}

// New creates a new Azure storage backend.
func New() common.Storage {
	return &Azure{}
}

// Configure sets up the backend with the necessary settings.
// Required settings for blob operations:
//   - accountName: Azure storage account name
//   - containerName: Azure blob container name
//
// The storage account key is creds.Secret; creds.Key is not used, and an
// accountKey entry in settings is an error.
//
// Optional settings for lifecycle management:
//   - subscriptionID: Azure subscription ID (required for lifecycle policies)
//   - resourceGroup: Azure resource group name (required for lifecycle policies)
//
// Optional settings:
//   - endpoint: Custom endpoint URL (for Azurite, etc.)
//   - multipartExpiry: age after which a multipart upload counts as aborted
//     (default 168h)
func (a *Azure) Configure(settings map[string]string, creds common.Credentials) error {
	return a.configure(settings, creds, true)
}

// NewManager returns an Azure backend that manages containers and serves
// every container of the account. It is configured like a storage backend,
// except that containerName is not required.
func NewManager(settings map[string]string, creds common.Credentials) (*Azure, error) {
	a := &Azure{}
	if err := a.configure(settings, creds, false); err != nil {
		return nil, err
	}
	return a, nil
}

// configure applies the settings. A storage backend needs a container; a
// manager does not.
func (a *Azure) configure(settings map[string]string, creds common.Credentials, needContainer bool) error {
	if err := common.RejectCredentialSettings(settings); err != nil {
		return err
	}
	expiry, err := multipart.ParseExpiry(settings)
	if err != nil {
		return err
	}
	a.multipartExpiry = expiry

	if a.TestContainerURL.URL().Host != "" { // If TestContainerURL is set, use it
		a.container = containerWrapper{a.TestContainerURL}
		return nil
	}

	accountName := settings["accountName"]
	containerName := settings["containerName"]

	if accountName == "" || creds.Secret == nil || (needContainer && containerName == "") {
		return common.ErrAccountNotSet
	}

	// Store for lifecycle operations
	a.accountName = accountName
	a.containerName = containerName
	a.subscriptionID = settings["subscriptionID"]
	a.resourceGroup = settings["resourceGroup"]

	// Set up blob operations client
	var credential *azblob.SharedKeyCredential
	err = creds.Open(func(_, secret []byte) error {
		var credErr error
		credential, credErr = azblob.NewSharedKeyCredential(accountName, string(secret))
		return credErr
	})
	if err != nil {
		return err
	}
	a.sharedKey = credential

	p := azblob.NewPipeline(credential, azblob.PipelineOptions{})

	base := settings["endpoint"]
	if base == "" {
		base = fmt.Sprintf("https://%s.blob.core.windows.net", accountName)
	}
	accountURL, err := url.Parse(base)
	if err != nil {
		return err
	}
	a.account = serviceWrapper{azblob.NewServiceURL(*accountURL, p)}

	if containerName != "" {
		u, parseErr := url.Parse(fmt.Sprintf("%s/%s", base, containerName))
		if parseErr != nil {
			return parseErr
		}
		a.container = containerWrapper{azblob.NewContainerURL(*u, p)}
	}

	// Optionally set up management client for lifecycle policies
	// This requires Azure AD authentication and subscription/resource group info
	if a.subscriptionID != "" && a.resourceGroup != "" {
		cred, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			// Don't fail configuration if management client setup fails
			// Lifecycle operations just won't be available
			return nil
		}

		clientFactory, err := armstorage.NewClientFactory(a.subscriptionID, cred, nil)
		if err != nil {
			return nil
		}

		a.mgmtClient = clientFactory.NewManagementPoliciesClient()
	}

	return nil
}

// Put stores an object in the backend.
func (a *Azure) Put(key string, data io.Reader) error {
	if a.container == nil {
		return common.ErrNotConfigured
	}
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	blob := a.container.NewBlockBlob(key)
	return blob.UploadFromReader(context.Background(), data)
}

// Get retrieves an object from the backend. A missing key returns an error
// that wraps common.ErrKeyNotFound.
func (a *Azure) Get(key string) (io.ReadCloser, error) {
	if a.container == nil {
		return nil, common.ErrNotConfigured
	}
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	r, err := a.container.NewBlockBlob(key).NewReader(context.Background())
	if err != nil {
		return nil, mapNotFound(err, key)
	}
	return r, nil
}

// Delete removes an object from the backend.
func (a *Azure) Delete(key string) error {
	if a.container == nil {
		return common.ErrNotConfigured
	}
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	blob := a.container.NewBlockBlob(key)
	return blob.Delete(context.Background())
}

// List returns a list of keys that start with the given prefix.
func (a *Azure) List(prefix string) ([]string, error) {
	if a.container == nil {
		return nil, common.ErrNotConfigured
	}
	return a.listKeys(context.Background(), prefix)
}

func (a *Azure) Archive(key string, destination common.Archiver) error {
	if destination == nil {
		return common.ErrArchiveDestinationNil
	}
	if a.container == nil {
		return common.ErrNotConfigured
	}
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	// The archived copy keeps the object's client-side encryption metadata
	// (or the archive is refused when the destination cannot store it). The
	// data and its metadata come from one Download response, so a concurrent
	// overwrite cannot pair one version's data with another's key ID (#243).
	ctx := context.TODO()
	rc, props, err := readWithProperties(ctx, a.container.NewBlockBlob(key))
	if err != nil {
		return mapNotFound(err, key)
	}
	defer func() { _ = rc.Close() }()

	return common.ArchiveCopy(ctx, key, rc, metadataFromProperties(props), destination)
}

// AddPolicy adds a new lifecycle policy by configuring Azure Blob lifecycle management.
func (a *Azure) AddPolicy(policy common.LifecyclePolicy) error {
	if policy.ID == "" {
		return common.ErrInvalidPolicy
	}
	if policy.Action != actionDelete && policy.Action != actionArchive {
		return common.ErrInvalidPolicy
	}

	// Check if management client is available
	if a.mgmtClient == nil {
		return ErrLifecycleNotAvailable
	}

	a.policiesMutex.Lock()
	defer a.policiesMutex.Unlock()

	ctx := context.Background()

	// Get existing management policy
	existing, err := a.mgmtClient.Get(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, nil)

	var rules []*armstorage.ManagementPolicyRule
	if err == nil && existing.ManagementPolicy.Properties != nil && existing.ManagementPolicy.Properties.Policy != nil && existing.ManagementPolicy.Properties.Policy.Rules != nil {
		// Remove existing rule with same name
		for _, rule := range existing.ManagementPolicy.Properties.Policy.Rules {
			if rule.Name != nil && *rule.Name != policy.ID {
				rules = append(rules, rule)
			}
		}
	}

	// Convert retention duration to days (minimum 1 day)
	days := float64(policy.Retention.Hours() / 24)
	if days < 1 {
		days = 1
	}
	daysAfterModification := float32(days)

	// Create new lifecycle rule
	enabled := true
	ruleType := armstorage.RuleTypeLifecycle
	blobType := "blockBlob"
	prefixMatch := fmt.Sprintf("%s/%s", a.containerName, policy.Prefix)

	newRule := &armstorage.ManagementPolicyRule{
		Name:    &policy.ID,
		Enabled: &enabled,
		Type:    &ruleType,
		Definition: &armstorage.ManagementPolicyDefinition{
			Filters: &armstorage.ManagementPolicyFilter{
				BlobTypes:   []*string{&blobType},
				PrefixMatch: []*string{&prefixMatch},
			},
		},
	}

	if policy.Action == "delete" {
		newRule.Definition.Actions = &armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{
				Delete: &armstorage.DateAfterModification{
					DaysAfterModificationGreaterThan: &daysAfterModification,
				},
			},
		}
	} else if policy.Action == "archive" {
		newRule.Definition.Actions = &armstorage.ManagementPolicyAction{
			BaseBlob: &armstorage.ManagementPolicyBaseBlob{
				TierToArchive: &armstorage.DateAfterModification{
					DaysAfterModificationGreaterThan: &daysAfterModification,
				},
			},
		}
	}

	rules = append(rules, newRule)

	// Create or update the management policy
	managementPolicy := armstorage.ManagementPolicy{
		Properties: &armstorage.ManagementPolicyProperties{
			Policy: &armstorage.ManagementPolicySchema{
				Rules: rules,
			},
		},
	}

	_, err = a.mgmtClient.CreateOrUpdate(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, managementPolicy, nil)
	return err
}

// RemovePolicy removes a lifecycle policy by updating Azure Blob lifecycle management.
func (a *Azure) RemovePolicy(id string) error {
	// Check if management client is available
	if a.mgmtClient == nil {
		return ErrLifecycleNotAvailable
	}

	a.policiesMutex.Lock()
	defer a.policiesMutex.Unlock()

	ctx := context.Background()

	// Get existing management policy
	existing, err := a.mgmtClient.Get(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, nil)
	if err != nil {
		// If policy doesn't exist, nothing to remove
		return nil
	}

	if existing.ManagementPolicy.Properties == nil || existing.ManagementPolicy.Properties.Policy == nil || existing.ManagementPolicy.Properties.Policy.Rules == nil {
		return nil
	}

	// Filter out the rule with the given ID
	var rules []*armstorage.ManagementPolicyRule
	for _, rule := range existing.ManagementPolicy.Properties.Policy.Rules {
		if rule.Name != nil && *rule.Name != id {
			rules = append(rules, rule)
		}
	}

	// If no rules left, delete the management policy
	if len(rules) == 0 {
		_, err = a.mgmtClient.Delete(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, nil)
		return err
	}

	// Otherwise, update with remaining rules
	managementPolicy := armstorage.ManagementPolicy{
		Properties: &armstorage.ManagementPolicyProperties{
			Policy: &armstorage.ManagementPolicySchema{
				Rules: rules,
			},
		},
	}

	_, err = a.mgmtClient.CreateOrUpdate(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, managementPolicy, nil)
	return err
}

// GetPolicies returns all lifecycle policies by fetching Azure Blob lifecycle management rules.
func (a *Azure) GetPolicies() ([]common.LifecyclePolicy, error) {
	// Check if management client is available
	if a.mgmtClient == nil {
		return []common.LifecyclePolicy{}, nil
	}

	a.policiesMutex.RLock()
	defer a.policiesMutex.RUnlock()

	ctx := context.Background()

	// Get management policy
	result, err := a.mgmtClient.Get(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, nil)
	if err != nil {
		// If no policy exists, return empty list
		return []common.LifecyclePolicy{}, nil
	}

	if result.ManagementPolicy.Properties == nil || result.ManagementPolicy.Properties.Policy == nil || result.ManagementPolicy.Properties.Policy.Rules == nil {
		return []common.LifecyclePolicy{}, nil
	}

	// Convert Azure management policy rules to common.LifecyclePolicy
	// Only include rules that match our container
	containerPrefix := a.containerName + "/"
	policies := make([]common.LifecyclePolicy, 0)

	for _, rule := range result.ManagementPolicy.Properties.Policy.Rules {
		if rule.Name == nil || rule.Definition == nil {
			continue
		}

		policy := common.LifecyclePolicy{
			ID: *rule.Name,
		}

		// Extract prefix from filters
		if rule.Definition.Filters != nil && rule.Definition.Filters.PrefixMatch != nil && len(rule.Definition.Filters.PrefixMatch) > 0 {
			prefix := *rule.Definition.Filters.PrefixMatch[0]
			// Only include rules for our container
			if len(prefix) >= len(containerPrefix) && prefix[:len(containerPrefix)] == containerPrefix {
				policy.Prefix = prefix[len(containerPrefix):]
			} else {
				continue // Skip rules for other containers
			}
		}

		// Determine action and retention
		if rule.Definition.Actions != nil && rule.Definition.Actions.BaseBlob != nil {
			if rule.Definition.Actions.BaseBlob.Delete != nil && rule.Definition.Actions.BaseBlob.Delete.DaysAfterModificationGreaterThan != nil { //nolint:gocritic // Nested conditions intentional for clarity

				policy.Action = "delete"
				policy.Retention = time.Duration(*rule.Definition.Actions.BaseBlob.Delete.DaysAfterModificationGreaterThan) * 24 * time.Hour
			} else if rule.Definition.Actions.BaseBlob.TierToArchive != nil && rule.Definition.Actions.BaseBlob.TierToArchive.DaysAfterModificationGreaterThan != nil {
				policy.Action = "archive"
				policy.Retention = time.Duration(*rule.Definition.Actions.BaseBlob.TierToArchive.DaysAfterModificationGreaterThan) * 24 * time.Hour
			} else {
				continue // Skip rules we don't understand
			}
		} else {
			continue
		}

		policies = append(policies, policy)
	}

	return policies, nil
}

// GetReplicationManager returns the replication manager for this backend.
// This method implements the common.ReplicationCapable interface.
func (a *Azure) GetReplicationManager() (common.ReplicationManager, error) {
	if a.replicationManager == nil {
		return nil, common.ErrReplicationNotSupported
	}
	return a.replicationManager, nil
}

// SetReplicationManager allows manually setting a replication manager.
// This is useful for testing or when you want to share a replication manager
// across multiple backends.
func (a *Azure) SetReplicationManager(rm common.ReplicationManager) {
	a.replicationManager = rm
}
