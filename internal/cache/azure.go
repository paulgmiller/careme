package cache

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
)

type blobCache struct {
	container *container.Client
}

var _ ListCache = (*blobCache)(nil)

// WithBackgroundReadRetries allows up to five SDK retries for Azure blob reads.
func WithBackgroundReadRetries(c Cache) Cache {
	if b, ok := c.(*blobCache); ok {
		return backgroundBlobReads{b}
	}
	return c
}

type backgroundBlobReads struct{ *blobCache }

func (b backgroundBlobReads) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return b.blobCache.Get(policy.WithRetryOptions(ctx, policy.RetryOptions{MaxRetries: 5}), key)
}

func newBlobCache(container string, transport http.RoundTripper) (*blobCache, error) {
	// Should come from config
	accountName, ok := os.LookupEnv("AZURE_STORAGE_ACCOUNT_NAME")
	if !ok {
		return nil, fmt.Errorf("AZURE_STORAGE_ACCOUNT_NAME could not be found")
	}

	accountKey, ok := os.LookupEnv("AZURE_STORAGE_PRIMARY_ACCOUNT_KEY")
	if !ok {
		return nil, fmt.Errorf("AZURE_STORAGE_PRIMARY_ACCOUNT_KEY could not be found")
	}

	cred, err := azblob.NewSharedKeyCredential(accountName, accountKey)
	if err != nil {
		return nil, fmt.Errorf("failed to create shared key credential: %w", err)
	}
	if transport == nil {
		transport = http.DefaultTransport
	}

	// The service URL for blob endpoints is usually in the form: http(s)://<account>.blob.core.windows.net/
	client, err := azblob.NewClientWithSharedKeyCredential(fmt.Sprintf("https://%s.blob.core.windows.net/", accountName), cred, &azblob.ClientOptions{
		Transport: &http.Client{Transport: transport},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create blob client: %w", err)
	}

	containerClient := client.ServiceClient().NewContainerClient(container)

	return &blobCache{
		container: containerClient,
	}, nil
}

// come back and use iterators or a queue?
func (fc *blobCache) List(ctx context.Context, prefix string, _ string) ([]string, error) {
	var keys []string
	pager := fc.container.NewListBlobsFlatPager(&azblob.ListBlobsFlatOptions{
		Prefix: &prefix,
	})

	for pager.More() {

		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to get next page of blobs: %w", err)
		}
		for _, blob := range page.Segment.BlobItems {
			keys = append(keys, strings.TrimPrefix(*blob.Name, prefix))
		}
	}

	return keys, nil
}

func (fc *blobCache) Exists(ctx context.Context, key string) (bool, error) {
	_, err := fc.container.NewBlockBlobClient(key).GetProperties(ctx, &blob.GetPropertiesOptions{})
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (fc *blobCache) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	stream, err := fc.container.NewBlockBlobClient(key).DownloadStream(ctx, &azblob.DownloadStreamOptions{})
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	return stream.Body, nil
}

func (fc *blobCache) Put(ctx context.Context, key, value string, opts PutOptions) error {
	return fc.PutReader(ctx, key, strings.NewReader(value), opts)
}

func (fc *blobCache) PutReader(ctx context.Context, key string, reader io.Reader, opts PutOptions) error {
	var access *blob.AccessConditions
	if opts.Condition == PutIfNoneMatch {
		access = &blob.AccessConditions{}
		access.ModifiedAccessConditions = &blob.ModifiedAccessConditions{}
		any := azcore.ETag("*")
		access.ModifiedAccessConditions.IfNoneMatch = &any
		// TODO: IfMatch support.
	}

	_, err := fc.container.NewBlockBlobClient(key).UploadStream(ctx, reader, &azblob.UploadStreamOptions{
		AccessConditions: access,
	})
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobAlreadyExists, bloberror.ResourceAlreadyExists) {
			return ErrAlreadyExists
		}
		if bloberror.HasCode(err, bloberror.ConditionNotMet, bloberror.TargetConditionNotMet, bloberror.SourceConditionNotMet) {
			return ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (fc *blobCache) Delete(ctx context.Context, key string) error {
	_, err := fc.container.NewBlockBlobClient(key).Delete(ctx, nil)
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// Legacy probably want to use Ensure cache for new ones.
func MakeCache() (ListCache, error) {
	return EnsureCache("recipes")
}

// take transport here?
func EnsureCache(container string) (ListCache, error) {
	_, ok := os.LookupEnv("AZURE_STORAGE_ACCOUNT_NAME")
	if ok {
		slog.Debug("Using Azure Blob Storage for cache", "container", container)
		// can pas in  otelhttp.NewTransport(http.DefaultTransport) but it creates a lot of noise
		return newBlobCache(container, http.DefaultTransport)
	}
	return NewFileCache(container), nil
}
