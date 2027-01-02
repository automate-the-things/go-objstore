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
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-pipeline-go/pipeline"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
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
type BlobAPI interface {
	UploadFromReader(ctx context.Context, r io.Reader) error
	NewReader(ctx context.Context) (io.ReadCloser, error)
	Delete(ctx context.Context) error
	// DeleteIfMatch deletes the blob only if it still has etag, which is not
	// empty.
	DeleteIfMatch(ctx context.Context, etag string) error
	GetProperties(ctx context.Context) (*BlobProperties, error)
	SetMetadata(ctx context.Context, metadata map[string]string) error
	SetHTTPHeaders(ctx context.Context, headers azblob.BlobHTTPHeaders) error
}

type ContainerAPI interface {
	NewBlockBlob(name string) BlobAPI
	ListBlobsFlat(ctx context.Context, prefix string) ([]string, error)
}

// metadataUploader is a blob that can take its headers and its metadata in the
// same write as its data.
type metadataUploader interface {
	uploadWithMetadata(ctx context.Context, r io.Reader, headers azblob.BlobHTTPHeaders, metadata map[string]string) error
}

// blobLister is a container whose listing holds more than the names.
type blobLister interface {
	listBlobs(ctx context.Context, prefix string) ([]listedBlob, error)
}

// listedBlob is one entry of a listing. metadata is nil when the listing does
// not tell the size.
type listedBlob struct {
	name     string
	metadata *common.Metadata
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
	// ErrLifecycleNotAvailable is the answer of every policy call of a store
	// without a management client, which cannot read or write the rules of its
	// account. It wraps common.ErrNotSupported.
	ErrLifecycleNotAvailable = fmt.Errorf("%w: lifecycle management not available: subscriptionID and resourceGroup required in configuration", common.ErrNotSupported)

	// errRuleOfOtherContainers is the answer of RemovePolicy for a rule that
	// the store shares with others.
	errRuleOfOtherContainers = fmt.Errorf("%w: the rule also covers blobs outside the container of this store, remove it in the lifecycle management of the storage account", common.ErrInvalidArgument)
)

// Function variables to enable unit testing without real network I/O.
var (
	azureUploadFn = func(ctx context.Context, r io.Reader, b azblob.BlockBlobURL, headers azblob.BlobHTTPHeaders, metadata map[string]string) error {
		_, err := azblob.UploadStreamToBlockBlob(ctx, r, b, azblob.UploadStreamToBlockBlobOptions{
			BlobHTTPHeaders: headers,
			Metadata:        metadata,
		})
		return err
	}
	azureDownloadFn = func(ctx context.Context, b azblob.BlockBlobURL) (io.ReadCloser, error) {
		resp, err := b.Download(ctx, 0, azblob.CountToEnd, azblob.BlobAccessConditions{}, false, azblob.ClientProvidedKeyOptions{})
		if err != nil {
			return nil, err
		}
		return resp.Body(azblob.RetryReaderOptions{}), nil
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
	azureListFn = func(ctx context.Context, c azblob.ContainerURL, prefix string) ([]listedBlob, error) {
		// Pre-allocate with reasonable capacity to reduce allocations
		blobs := make([]listedBlob, 0, 100)
		marker := azblob.Marker{}

		for marker.NotDone() {
			listBlob, err := c.ListBlobsFlatSegment(ctx, marker, azblob.ListBlobsSegmentOptions{
				Prefix: prefix,
			})
			if err != nil {
				return nil, err
			}

			for i := range listBlob.Segment.BlobItems {
				item := &listBlob.Segment.BlobItems[i]
				blob := listedBlob{name: item.Name}
				if size := item.Properties.ContentLength; size != nil {
					blob.metadata = &common.Metadata{
						Size:         *size,
						LastModified: item.Properties.LastModified,
						ETag:         headerETag(string(item.Properties.Etag)),
					}
				}
				blobs = append(blobs, blob)
			}

			marker = listBlob.NextMarker
		}

		return blobs, nil
	}
)

// headerETag returns the ETag of a listing as the ETag header of the same blob
// has it: a listing leaves the quotes out.
func headerETag(etag string) string {
	if etag == "" || strings.HasPrefix(etag, `"`) {
		return etag
	}
	return `"` + etag + `"`
}

func (c containerWrapper) NewBlockBlob(name string) BlobAPI {
	return blobWrapper{c.ContainerURL.NewBlockBlobURL(name)}
}

func (c containerWrapper) ListBlobsFlat(ctx context.Context, prefix string) ([]string, error) {
	blobs, err := c.listBlobs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(blobs))
	for i, blob := range blobs {
		keys[i] = blob.name
	}
	return keys, nil
}

// listBlobs implements blobLister.
func (c containerWrapper) listBlobs(ctx context.Context, prefix string) ([]listedBlob, error) {
	return azureListFn(ctx, c.ContainerURL, prefix)
}

func (b blobWrapper) UploadFromReader(ctx context.Context, r io.Reader) error {
	return b.uploadWithMetadata(ctx, r, azblob.BlobHTTPHeaders{}, nil)
}

// uploadWithMetadata implements metadataUploader.
func (b blobWrapper) uploadWithMetadata(ctx context.Context, r io.Reader, headers azblob.BlobHTTPHeaders, metadata map[string]string) error {
	return azureUploadFn(ctx, r, b.BlockBlobURL, headers, metadata)
}
func (b blobWrapper) NewReader(ctx context.Context) (io.ReadCloser, error) {
	return azureDownloadFn(ctx, b.BlockBlobURL)
}
func (b blobWrapper) Delete(ctx context.Context) error {
	return azureDeleteFn(ctx, b.BlockBlobURL)
}
func (b blobWrapper) DeleteIfMatch(ctx context.Context, etag string) error {
	_, err := b.BlockBlobURL.Delete(ctx, azblob.DeleteSnapshotsOptionNone, azblob.BlobAccessConditions{
		ModifiedAccessConditions: azblob.ModifiedAccessConditions{IfMatch: azblob.ETag(etag)},
	})
	return err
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

// storedBytes is a pipeline whose responses hold the bytes of a blob as they are
// stored. Without it net/http asks for gzip itself and decompresses a blob with
// that content encoding, which fails for one that holds ciphertext.
type storedBytes struct{ pipeline.Pipeline }

// Do implements pipeline.Pipeline.
func (p storedBytes) Do(ctx context.Context, methodFactory pipeline.Factory, request pipeline.Request) (pipeline.Response, error) {
	request.Header.Set("Accept-Encoding", "identity")
	return p.Pipeline.Do(ctx, methodFactory, request)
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

	p := storedBytes{azblob.NewPipeline(credential, azblob.PipelineOptions{})}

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

// DeleteIfUnmodified implements common.ConditionalDeleter. It deletes key if its
// LastModified still equals lastModified and Blob Storage finds the ETag read
// with that time at the moment of the delete. Blob Storage keeps the time in
// whole seconds.
func (a *Azure) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	if a.container == nil {
		return common.ErrNotConfigured
	}
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	blob := a.container.NewBlockBlob(key)
	props, err := blob.GetProperties(ctx)
	if err != nil {
		return mapNotFound(err, key)
	}
	if !props.LastModified.Equal(lastModified) {
		return fmt.Errorf("%w: %s", common.ErrObjectChanged, key)
	}
	if props.ETag == "" {
		// The client sends no condition for an empty ETag.
		return fmt.Errorf("%w: the service gave no ETag of %s to delete it by", common.ErrNotSupported, key)
	}
	err = blob.DeleteIfMatch(ctx, props.ETag)
	// The code and not the status: a blob under a lease is a 412 as well.
	var refused azblob.StorageError
	if errors.As(err, &refused) && refused.ServiceCode() == azblob.ServiceCodeConditionNotMet {
		return fmt.Errorf("%w: %s: %w", common.ErrObjectChanged, key, err)
	}
	return mapNotFound(err, key)
}

// List returns a list of keys that start with the given prefix.
func (a *Azure) List(prefix string) ([]string, error) {
	if a.container == nil {
		return nil, common.ErrNotConfigured
	}
	return a.listKeys(context.Background(), prefix)
}

func (a *Azure) Archive(key string, destination common.Archiver) error {
	rc, err := a.Get(key)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	return destination.Put(key, rc)
}

// isNoManagementPolicy reports whether err is Azure's answer that the account
// has no management policy. Any other error, also a 404 for the account or its
// resource group, says nothing about the rules the account holds.
func isNoManagementPolicy(err error) bool {
	var respErr *azcore.ResponseError
	return errors.As(err, &respErr) && respErr.StatusCode == http.StatusNotFound &&
		respErr.ErrorCode == "ManagementPolicyNotFound"
}

// accountRuleLocks holds a lock for each storage account by its name.
var accountRuleLocks = struct {
	sync.Mutex
	byName map[string]*sync.Mutex
}{byName: map[string]*sync.Mutex{}}

// lockAccountRules takes the lock on the management policy of a storage account
// and returns the function that gives it back. Every container of the account
// has its rules in that one policy, and a write replaces all of it, so a store
// holds the lock from its read to its write. It is the same lock for every
// store of the account in the process.
func lockAccountRules(account string) (unlock func()) {
	// The case of the letters does not make another account.
	name := strings.ToLower(account)
	accountRuleLocks.Lock()
	lock := accountRuleLocks.byName[name]
	if lock == nil {
		lock = new(sync.Mutex)
		accountRuleLocks.byName[name] = lock
	}
	accountRuleLocks.Unlock()
	lock.Lock()
	return lock.Unlock
}

// AddPolicy adds a new lifecycle policy by configuring Azure Blob lifecycle management.
// The stores of one storage account in a process change its rules one at a time.
func (a *Azure) AddPolicy(policy common.LifecyclePolicy) error {
	if err := policy.ValidateWritable(); err != nil {
		return err
	}

	// Check if management client is available
	if a.mgmtClient == nil {
		return ErrLifecycleNotAvailable
	}

	defer lockAccountRules(a.accountName)()
	a.policiesMutex.Lock()
	defer a.policiesMutex.Unlock()

	ctx := context.Background()

	// Get existing management policy
	existing, err := a.mgmtClient.Get(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, nil)

	// The write below replaces every rule of the account, so a configuration
	// that could not be read is never taken for an empty one.
	if err != nil && !isNoManagementPolicy(err) {
		return fmt.Errorf("read the management policy: %w", err)
	}

	var rules []*armstorage.ManagementPolicyRule
	if err == nil && existing.ManagementPolicy.Properties != nil && existing.ManagementPolicy.Properties.Policy != nil && existing.ManagementPolicy.Properties.Policy.Rules != nil {
		// Remove existing rule with same name
		for _, rule := range existing.ManagementPolicy.Properties.Policy.Rules {
			if rule.Name == nil || *rule.Name != policy.ID {
				rules = append(rules, rule)
				continue
			}
			// The new rule would lose what a policy does not hold, and the
			// name may belong to a rule of another container.
			if _, whole, _ := a.rulePolicy(rule); !whole {
				return fmt.Errorf("%w: %q", common.ErrProviderOnlyPolicy, policy.ID)
			}
		}
	}

	daysAfterModification := ruleDays(policy.Retention)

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
// The rules belong to the storage account, so a rule that can act on another
// container too, such as one without a prefix, is refused with an error that
// wraps common.ErrInvalidArgument, and every rule stays as it was. The stores of
// one storage account in a process change its rules one at a time.
func (a *Azure) RemovePolicy(id string) error {
	// Check if management client is available
	if a.mgmtClient == nil {
		return ErrLifecycleNotAvailable
	}

	defer lockAccountRules(a.accountName)()
	a.policiesMutex.Lock()
	defer a.policiesMutex.Unlock()

	ctx := context.Background()

	// Get existing management policy
	existing, err := a.mgmtClient.Get(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, nil)
	if err != nil {
		// If policy doesn't exist, nothing to remove
		if isNoManagementPolicy(err) {
			return nil
		}
		return fmt.Errorf("read the management policy: %w", err)
	}

	if existing.ManagementPolicy.Properties == nil || existing.ManagementPolicy.Properties.Policy == nil || existing.ManagementPolicy.Properties.Policy.Rules == nil {
		return nil
	}

	// Filter out the rule with the given ID
	var rules []*armstorage.ManagementPolicyRule
	for _, rule := range existing.ManagementPolicy.Properties.Policy.Rules {
		// A rule without a name is never the one to remove.
		if rule.Name == nil || *rule.Name != id {
			rules = append(rules, rule)
			continue
		}
		if !a.ownsRule(rule) {
			return fmt.Errorf("%w: %q", errRuleOfOtherContainers, id)
		}
	}

	// Without a match there is nothing to write.
	if len(rules) == len(existing.ManagementPolicy.Properties.Policy.Rules) {
		return nil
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
// Without a management client it returns ErrLifecycleNotAvailable. The read ends
// with context.DeadlineExceeded when Azure gives no answer within a minute.
func (a *Azure) GetPolicies() ([]common.LifecyclePolicy, error) {
	ctx, cancel := context.WithTimeout(context.Background(), providerrule.ReadLimit)
	defer cancel()
	rules, err := a.managementRules(ctx)
	if err != nil {
		return nil, err
	}

	// Convert Azure management policy rules to common.LifecyclePolicy
	// Only include rules that match our container
	policies := make([]common.LifecyclePolicy, 0)
	for _, rule := range rules {
		if policy, whole, ok := a.rulePolicy(rule); ok {
			if !whole {
				providerrule.Mark(&policy)
			}
			policies = append(policies, policy)
		}
	}
	return policies, nil
}

func init() {
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		// An unexported method is found on a type that embeds *Azure too.
		if source, ok := v.(interface {
			ruleReader() providerrule.Reader[common.LifecyclePolicy]
		}); ok {
			return source.ruleReader()
		}
		return nil
	})
	providerrule.RegisterSource(func(v any) *providerrule.Source[common.LifecyclePolicy] {
		if source, ok := v.(interface {
			ruleSource() *providerrule.Source[common.LifecyclePolicy]
		}); ok {
			return source.ruleSource()
		}
		return nil
	})
}

func (a *Azure) ruleReader() providerrule.Reader[common.LifecyclePolicy] { return a.lifecycleRules }

func (a *Azure) ruleSource() *providerrule.Source[common.LifecyclePolicy] {
	return &providerrule.Source[common.LifecyclePolicy]{Store: a, Read: a.lifecycleRulesContext}
}

// lifecycleRules is lifecycleRulesContext with a limit of its own.
func (a *Azure) lifecycleRules() (policies []common.LifecyclePolicy, providerOnly []string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), providerrule.ReadLimit)
	defer cancel()
	return a.lifecycleRulesContext(ctx)
}

// lifecycleRulesContext returns the policies of the enabled rules that reach
// the container, and the IDs of those only Azure can apply: the rules a policy
// does not state in full, and those with no action a policy can name, which are
// not among the policies. The read ends with ctx.
func (a *Azure) lifecycleRulesContext(ctx context.Context) (policies []common.LifecyclePolicy, providerOnly []string, err error) {
	rules, err := a.managementRules(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, rule := range rules {
		if rule == nil || (rule.Enabled != nil && !*rule.Enabled) {
			continue
		}
		policy, whole, ok := a.rulePolicy(rule)
		if ok {
			if !whole {
				providerrule.Mark(&policy)
			}
			policies = append(policies, policy)
		}
		if !whole && a.ruleReaches(rule) {
			id := ruleWithoutName
			if rule.Name != nil && *rule.Name != "" {
				id = *rule.Name
			}
			providerOnly = append(providerOnly, id)
		}
	}
	return policies, providerOnly, nil
}

// ruleWithoutName stands for the ID of a rule that has none.
const ruleWithoutName = "(rule without a name)"

// ruleReaches reports whether rule can act on blobs of the container.
func (a *Azure) ruleReaches(rule *armstorage.ManagementPolicyRule) bool {
	if rule.Definition == nil {
		return false
	}
	_, reaches, _ := ruleScope(rule.Definition.Filters, a.containerName+"/")
	return reaches
}

// ownsRule reports whether rule can act on no blob outside the container: it
// has prefixes, and each lies below the container. "box" without a slash is also
// the start of "box2/".
func (a *Azure) ownsRule(rule *armstorage.ManagementPolicyRule) bool {
	if rule.Definition == nil || rule.Definition.Filters == nil {
		return false
	}
	matches := rule.Definition.Filters.PrefixMatch
	return len(matches) > 0 && !slices.ContainsFunc(matches, func(match *string) bool {
		return match == nil || !strings.HasPrefix(*match, a.containerName+"/")
	})
}

// managementRules reads the lifecycle rules of the storage account. There are
// none without a management policy. Without a management client nobody knows, so
// the answer is ErrLifecycleNotAvailable. The wait for the lock and the call of
// Azure end with ctx.
func (a *Azure) managementRules(ctx context.Context) ([]*armstorage.ManagementPolicyRule, error) {
	// Check if management client is available
	if a.mgmtClient == nil {
		return nil, ErrLifecycleNotAvailable
	}

	if err := policyrev.Poll(ctx, a.policiesMutex.TryRLock); err != nil {
		return nil, err
	}
	defer a.policiesMutex.RUnlock()

	// Get management policy
	result, err := a.mgmtClient.Get(ctx, a.resourceGroup, a.accountName, armstorage.ManagementPolicyNameDefault, nil)
	if err != nil {
		if isNoManagementPolicy(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the management policy: %w", err)
	}

	if result.ManagementPolicy.Properties == nil || result.ManagementPolicy.Properties.Policy == nil {
		return nil, nil
	}
	return result.ManagementPolicy.Properties.Policy.Rules, nil
}

// rulePolicy returns the lifecycle policy of a rule. ok is false for a rule
// that does not reach the container or has no action a policy can name. whole
// tells whether the policy states the rule in full, so that AddPolicy would
// write the same rule for it.
func (a *Azure) rulePolicy(rule *armstorage.ManagementPolicyRule) (policy common.LifecyclePolicy, whole, ok bool) {
	if rule.Name == nil || rule.Definition == nil ||
		rule.Definition.Actions == nil || rule.Definition.Actions.BaseBlob == nil {
		return common.LifecyclePolicy{}, false, false
	}
	prefix, reaches, onlyPrefix := ruleScope(rule.Definition.Filters, a.containerName+"/")
	if !reaches {
		return common.LifecyclePolicy{}, false, false
	}
	policy = common.LifecyclePolicy{ID: *rule.Name, Prefix: prefix}

	// actions and base lose the action the policy holds. What is left, also on
	// snapshots and versions, is what the policy does not state.
	actions, base := *rule.Definition.Actions, *rule.Definition.Actions.BaseBlob
	actions.BaseBlob = nil
	var after armstorage.DateAfterModification
	switch {
	case base.Delete != nil && base.Delete.DaysAfterModificationGreaterThan != nil:
		policy.Action = actionDelete
		after, base.Delete = *base.Delete, nil
	case base.TierToArchive != nil && base.TierToArchive.DaysAfterModificationGreaterThan != nil:
		policy.Action = actionArchive
		after, base.TierToArchive = *base.TierToArchive, nil
	default:
		return common.LifecyclePolicy{}, false, false
	}
	var known bool
	policy.Retention, known = retentionFromAge(after)
	whole = onlyPrefix && known && (rule.Enabled == nil || *rule.Enabled) &&
		reflect.ValueOf(actions).IsZero() && reflect.ValueOf(base).IsZero()
	return policy, whole, true
}

// ruleScope returns the prefix of a rule inside the container, whether the rule
// reaches the container at all, and whether that prefix is the rule's whole
// filter: one prefix below exactly this container, for block blobs, and no
// other condition. A rule without a prefix covers every container.
func ruleScope(filters *armstorage.ManagementPolicyFilter, containerPrefix string) (prefix string, reaches, whole bool) {
	if filters == nil || len(filters.PrefixMatch) == 0 {
		return "", true, false
	}
	for _, match := range filters.PrefixMatch {
		if match == nil {
			reaches = true
			continue
		}
		if below, ok := strings.CutPrefix(*match, containerPrefix); ok {
			prefix, reaches, whole = below, true, len(filters.PrefixMatch) == 1
			break
		}
		// "box" also matches the container "box" with every key in it.
		reaches = reaches || strings.HasPrefix(containerPrefix, *match)
	}
	rest := *filters
	rest.PrefixMatch, rest.BlobTypes = nil, nil
	blockOnly := len(filters.BlobTypes) == 1 && filters.BlobTypes[0] != nil &&
		strings.EqualFold(*filters.BlobTypes[0], "blockBlob")
	return prefix, reaches, whole && blockOnly && reflect.ValueOf(rest).IsZero()
}

// ruleDays returns the age that AddPolicy writes for a retention above zero. It
// is rounded up to whole days, so the rule never acts earlier than asked.
func ruleDays(retention time.Duration) float32 {
	return float32((retention-1)/(24*time.Hour) + 1)
}

// retentionFromAge returns the age since modification of a rule, and whether
// that is the rule's whole age condition and AddPolicy writes the same age for
// it: it writes whole days only.
func retentionFromAge(after armstorage.DateAfterModification) (retention time.Duration, whole bool) {
	days := after.DaysAfterModificationGreaterThan
	if days == nil {
		return 0, false
	}
	age := float64(*days) * float64(24*time.Hour)
	if !(age >= 1 && age < math.MaxInt64) {
		return 0, false
	}
	retention = time.Duration(age)
	after.DaysAfterModificationGreaterThan = nil
	return retention, ruleDays(retention) == *days && reflect.ValueOf(after).IsZero()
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
