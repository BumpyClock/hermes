package hermes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoadManagedDefinitionsPinnedReleaseAndCacheFallback(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	transport := managedReleaseTransport(t, "synthetic-1", manifest, archive)

	loaded, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache, Transport: transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Snapshot == nil || loaded.Version != "synthetic-1" || loaded.Digest == "" ||
		loaded.Source != "managed-release" || loaded.CacheStatus != "activated" || !loaded.Updated || loaded.Warning != nil {
		t.Fatalf("unexpected fresh managed outcome: %+v", loaded)
	}

	fallback, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedTransport(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("upstream unavailable")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if fallback.Snapshot == nil || fallback.Source != "managed-cache" || fallback.Warning == nil || fallback.Updated {
		t.Fatalf("expected warned cached fallback, got %+v", fallback)
	}
}

func TestLoadManagedDefinitionsPinnedCurrentCacheSkipsArchiveDownload(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	base := managedReleaseTransport(t, "synthetic-1", manifest, archive)
	// http.Client calls RoundTrip on the caller's goroutine, so the map needs no lock.
	requests := map[string]int{}
	counted := managedTransport(func(request *http.Request) (*http.Response, error) {
		requests[request.URL.String()]++
		return base.RoundTrip(request)
	})
	archiveRequests := func() int {
		total := 0
		for target, count := range requests {
			if strings.HasSuffix(target, ".tar") {
				total += count
			}
		}
		return total
	}
	options := ManagedDefinitionsOptions{Version: "synthetic-1", CacheDirectory: cache, Transport: counted}

	activated, err := LoadManagedDefinitions(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if activated.UpdateStatus != "pinned-new" || !activated.Updated || archiveRequests() != 1 {
		t.Fatalf("pinned activation = %+v, archive requests = %d", activated, archiveRequests())
	}

	clear(requests)
	current, err := LoadManagedDefinitions(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if current.Snapshot == nil || current.Digest != activated.Digest || current.Source != "managed-cache" ||
		current.CacheStatus != "current" || current.UpdateStatus != "cache-current" || current.Updated || current.Warning != nil {
		t.Fatalf("pinned current cache = %+v", current)
	}
	if archiveRequests() != 0 {
		t.Fatalf("pinned current cache downloaded the archive: %v", requests)
	}
	descriptorURL := "https://api.github.com/repos/BumpyClock/hermes-definitions/releases/tags/synthetic-1"
	manifestURL := "https://github.com/BumpyClock/hermes-definitions/releases/download/synthetic-1/manifest.json"
	if requests[descriptorURL] != 1 || requests[manifestURL] != 1 {
		t.Fatalf("pinned current cache must still check the published release: %v", requests)
	}
}

func TestLoadManagedDefinitionsAutomaticFallbackSkipsCorruptNewestCache(t *testing.T) {
	baseManifest, archive := managedBundle(t)
	oldManifest := automaticManifest(t, baseManifest, "definition-old")
	newManifest := automaticManifest(t, baseManifest, "definition-new")
	cache := t.TempDir()
	for _, release := range []automaticRelease{
		{tag: "definition-old", publishedAt: "2026-01-01T00:00:00Z", manifest: oldManifest, archive: archive},
		{tag: "definition-new", publishedAt: "2026-01-02T00:00:00Z", manifest: newManifest, archive: archive},
	} {
		if _, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
			Automatic: true, CacheDirectory: cache, Transport: managedAutomaticTransport(t, []automaticRelease{release}),
		}); err != nil {
			t.Fatal(err)
		}
	}
	offline := ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache,
		Transport: managedTransport(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("release inventory unavailable")
		}),
	}

	newest, err := LoadManagedDefinitions(context.Background(), offline)
	if err != nil {
		t.Fatal(err)
	}
	if newest.Version != "definition-new" || newest.UpdateStatus != "cache-after-failure" || newest.Warning == nil {
		t.Fatalf("automatic fallback with intact newest cache = %+v", newest)
	}

	newBundle := filepath.Join(cache, "snapshots", "definition-new", digestFromManifest(t, newManifest), "bundle.tar")
	if err = os.WriteFile(newBundle, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	older, err := LoadManagedDefinitions(context.Background(), offline)
	if err != nil {
		t.Fatal(err)
	}
	if older.Version != "definition-old" || older.Snapshot == nil || older.UpdateStatus != "cache-after-failure" || older.Warning == nil {
		t.Fatalf("automatic fallback with corrupt newest cache = %+v", older)
	}
}

func TestLoadManagedDefinitionsAutomaticSelectsChronologicalCompatibleRelease(t *testing.T) {
	baseManifest, archive := managedBundle(t)
	oldManifest := automaticManifest(t, baseManifest, "definition-old")
	newManifest := automaticManifest(t, baseManifest, "definition-new")
	incompatible := bytes.Replace(automaticManifest(t, baseManifest, "incompatible"), []byte(`"metadata.text"`), []byte(`"unknown.aaaaa"`), 1)
	releases := []automaticRelease{
		{tag: "future-prerelease", publishedAt: "2026-01-04T00:00:00Z", prerelease: true, manifest: newManifest, archive: archive},
		{tag: "incompatible", publishedAt: "2026-01-03T00:00:00Z", manifest: incompatible, archive: archive},
		{tag: "definition-old", publishedAt: "2026-01-01T00:00:00Z", manifest: oldManifest, archive: archive},
		{tag: "definition-new", publishedAt: "2026-01-02T00:00:00Z", manifest: newManifest, archive: archive},
	}
	cache := t.TempDir()
	transport := managedAutomaticTransport(t, releases)
	loaded, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache, Transport: transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Version != "definition-new" || loaded.Source != "managed-release" || loaded.UpdateStatus != "update-new" || !loaded.Updated {
		t.Fatalf("automatic activation = %+v", loaded)
	}

	current, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache, Transport: transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	if current.Version != "definition-new" || current.Source != "managed-cache" || current.UpdateStatus != "cache-current" || current.Updated || current.Warning != nil {
		t.Fatalf("automatic current cache = %+v", current)
	}

	fallback, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache,
		Transport: managedTransport(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("release inventory unavailable")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if fallback.Version != "definition-new" || fallback.UpdateStatus != "cache-after-failure" || fallback.Warning == nil {
		t.Fatalf("automatic cache fallback = %+v", fallback)
	}

	brokenManifest := automaticManifest(t, baseManifest, "definition-broken")
	brokenArchive := append([]byte(nil), archive...)
	brokenArchive[len(brokenArchive)-1] = 1
	invalidCandidate, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache,
		Transport: managedAutomaticTransport(t, []automaticRelease{
			{tag: "definition-broken", publishedAt: "2026-01-05T00:00:00Z", manifest: brokenManifest, archive: brokenArchive},
			{tag: "definition-new", publishedAt: "2026-01-02T00:00:00Z", manifest: newManifest, archive: archive},
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if invalidCandidate.Version != "definition-new" || invalidCandidate.UpdateStatus != "cache-after-failure" || invalidCandidate.Warning == nil {
		t.Fatalf("invalid automatic candidate fallback = %+v", invalidCandidate)
	}
}

func TestLoadManagedDefinitionsAutomaticPaginationAndPinnedRollback(t *testing.T) {
	baseManifest, archive := managedBundle(t)
	oldManifest := automaticManifest(t, baseManifest, "definition-old")
	newManifest := automaticManifest(t, baseManifest, "definition-new")
	cache := t.TempDir()
	oldTransport := managedReleaseTransport(t, "definition-old", oldManifest, archive)
	if _, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "definition-old", CacheDirectory: cache, Transport: oldTransport,
	}); err != nil {
		t.Fatal(err)
	}

	releases := make([]automaticRelease, 0, automaticReleasePageSize+1)
	for i := 0; i < automaticReleasePageSize; i++ {
		releases = append(releases, automaticRelease{
			tag: fmt.Sprintf("draft-%02d", i), publishedAt: "2026-01-03T00:00:00Z", draft: true,
		})
	}
	releases = append(releases, automaticRelease{
		tag: "definition-new", publishedAt: "2026-01-02T00:00:00Z", manifest: newManifest, archive: archive,
	})
	paginated, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache, Transport: managedAutomaticTransport(t, releases),
	})
	if err != nil {
		t.Fatal(err)
	}
	if paginated.Version != "definition-new" || paginated.UpdateStatus != "update-new" || paginated.Warning != nil {
		t.Fatalf("automatic pagination outcome = %+v", paginated)
	}

	rolledBack, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "definition-old", CacheDirectory: cache,
		Transport: managedTransport(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("offline rollback")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rolledBack.Version != "definition-old" || rolledBack.Warning == nil || rolledBack.UpdateStatus != "cache-after-failure" {
		t.Fatalf("pinned rollback outcome = %+v", rolledBack)
	}
}

func TestLoadManagedDefinitionsAutomaticCacheUsesReleaseTagTieBreak(t *testing.T) {
	baseManifest, archive := managedBundle(t)
	manifestA := automaticManifest(t, baseManifest, "definition-a")
	manifestZ := automaticManifest(t, baseManifest, "definition-z")
	const publishedAt = "2026-01-02T00:00:00Z"
	cache := t.TempDir()

	// Activate the tag that loses the tie last, so recency of activation cannot
	// explain the selected release.
	for _, release := range []automaticRelease{
		{tag: "definition-z", publishedAt: publishedAt, manifest: manifestZ, archive: archive},
		{tag: "definition-a", publishedAt: publishedAt, manifest: manifestA, archive: archive},
	} {
		if _, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
			Automatic: true, CacheDirectory: cache, Transport: managedAutomaticTransport(t, []automaticRelease{release}),
		}); err != nil {
			t.Fatal(err)
		}
	}

	ordered, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache,
		Transport: managedAutomaticTransport(t, []automaticRelease{
			{tag: "definition-a", publishedAt: publishedAt, manifest: manifestA, archive: archive},
			{tag: "definition-z", publishedAt: publishedAt, manifest: manifestZ, archive: archive},
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ordered.Version != "definition-z" || ordered.UpdateStatus != "cache-current" {
		t.Fatalf("live equal-time tag ordering = %+v", ordered)
	}

	fallback, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache,
		Transport: managedTransport(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("inventory outage")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if fallback.Version != "definition-z" || fallback.UpdateStatus != "cache-after-failure" || fallback.Warning == nil {
		t.Fatalf("cached equal-time tag ordering = %+v", fallback)
	}
}

func TestLoadManagedDefinitionsCoordinatesAutomaticAndPinnedStartup(t *testing.T) {
	baseManifest, archive := managedBundle(t)
	oldManifest := automaticManifest(t, baseManifest, "definition-old")
	newManifest := automaticManifest(t, baseManifest, "definition-new")
	automatic := managedAutomaticTransport(t, []automaticRelease{
		{tag: "definition-new", publishedAt: "2026-01-02T00:00:00Z", manifest: newManifest, archive: archive},
	})
	pinned := managedReleaseTransport(t, "definition-old", oldManifest, archive)
	transport := managedTransport(func(request *http.Request) (*http.Response, error) {
		if strings.Contains(request.URL.String(), "definition-old") {
			return pinned.RoundTrip(request)
		}
		return automatic.RoundTrip(request)
	})
	cache := t.TempDir()
	type result struct {
		loaded *ManagedDefinitions
		err    error
	}
	results := make(chan result, 2)
	for _, options := range []ManagedDefinitionsOptions{
		{Automatic: true, CacheDirectory: cache, Transport: transport},
		{Version: "definition-old", CacheDirectory: cache, Transport: transport},
	} {
		go func(options ManagedDefinitionsOptions) {
			loaded, err := LoadManagedDefinitions(context.Background(), options)
			results <- result{loaded: loaded, err: err}
		}(options)
	}
	versions := map[string]bool{}
	for range 2 {
		outcome := <-results
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		versions[outcome.loaded.Version] = true
	}
	if !versions["definition-new"] || !versions["definition-old"] {
		t.Fatalf("coordinated startup versions = %v", versions)
	}
}

// Automatic mode must not activate a release that an exact pin of its tag
// could never load, or pinned rollback to that tag would fail.
func TestLoadManagedDefinitionsAutomaticRejectsManifestVersionTagMismatch(t *testing.T) {
	baseManifest, archive := managedBundle(t)
	oldManifest := automaticManifest(t, baseManifest, "definition-old")
	mislabeled := automaticManifest(t, baseManifest, "definition-new")
	cache := t.TempDir()
	mismatch := managedAutomaticTransport(t, []automaticRelease{
		{tag: "release-new", publishedAt: "2026-01-02T00:00:00Z", manifest: mislabeled, archive: archive},
	})

	_, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache, Transport: mismatch,
	})
	want := `release manifest version "definition-new" does not match release tag "release-new"`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("mismatched automatic release error = %v, want %q", err, want)
	}
	if entries, readErr := os.ReadDir(filepath.Join(cache, "identities")); readErr != nil || len(entries) != 0 {
		t.Fatalf("mismatched release recorded identities %v, err %v", entries, readErr)
	}

	if _, err = LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache,
		Transport: managedAutomaticTransport(t, []automaticRelease{
			{tag: "definition-old", publishedAt: "2026-01-01T00:00:00Z", manifest: oldManifest, archive: archive},
		}),
	}); err != nil {
		t.Fatal(err)
	}
	fallback, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Automatic: true, CacheDirectory: cache, Transport: mismatch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fallback.Version != "definition-old" || fallback.UpdateStatus != "cache-after-failure" ||
		fallback.Warning == nil || !strings.Contains(fallback.Warning.Error(), want) {
		t.Fatalf("mismatched automatic release fallback = %+v", fallback)
	}
}

func TestLoadManagedDefinitionsAutomaticRejectsConflictingMode(t *testing.T) {
	_, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "definition-old", Automatic: true, CacheDirectory: t.TempDir(),
	})
	if err == nil || !strings.Contains(err.Error(), "cannot specify") {
		t.Fatalf("conflicting managed mode = %v", err)
	}
}

func TestLoadManagedDefinitionsPinnedRejectsDescriptorAndManifestMismatches(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	descriptorMismatch := managedTransport(func(request *http.Request) (*http.Response, error) {
		if strings.Contains(request.URL.Path, "/releases/tags/synthetic-1") {
			body := `{"tag_name":"other-release","draft":false,"prerelease":false,"assets":[]}`
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
		}
		return nil, fmt.Errorf("unexpected request %s", request.URL)
	})
	_, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache, Transport: descriptorMismatch,
	})
	if err == nil || !strings.Contains(err.Error(), "requested stable release") {
		t.Fatalf("descriptor tag mismatch = %v", err)
	}

	wrongManifest := automaticManifest(t, manifest, "other-version")
	_, err = LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", wrongManifest, archive),
	})
	if err == nil || !strings.Contains(err.Error(), "does not match pin") {
		t.Fatalf("manifest version mismatch = %v", err)
	}
}

func TestLoadManagedDefinitionsUsesCacheForAcquisitionDeadlines(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	if _, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", manifest, archive),
	}); err != nil {
		t.Fatal(err)
	}

	for name, transport := range map[string]http.RoundTripper{
		"request": managedTransport(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
		"body": managedDeadlineBodyTransport(t, "synthetic-1", manifest, archive),
	} {
		t.Run(name, func(t *testing.T) {
			loaded, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
				Version: "synthetic-1", CacheDirectory: cache, Transport: transport,
			})
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Snapshot == nil || loaded.Warning == nil || !errors.Is(loaded.Warning, context.DeadlineExceeded) {
				t.Fatalf("expected warned cached timeout fallback, got %+v", loaded)
			}
		})
	}

	_, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: t.TempDir(),
		Transport: managedTransport(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cold-cache timeout = %v, want fatal deadline error", err)
	}
}

func TestLoadManagedDefinitionsCallerCancellationDoesNotUseCache(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	if _, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", manifest, archive),
	}); err != nil {
		t.Fatal(err)
	}
	for name, cancelled := range map[string]context.Context{
		"cancelled": func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}(),
		"deadline": func() context.Context {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			return ctx
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadManagedDefinitions(cancelled, ManagedDefinitionsOptions{
				Version: "synthetic-1", CacheDirectory: cache,
				Transport: managedTransport(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("must not request after caller cancellation")
				}),
			})
			if !errors.Is(err, cancelled.Err()) {
				t.Fatalf("caller cancellation = %v, want %v", err, cancelled.Err())
			}
		})
	}

	t.Run("during-discovery", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := LoadManagedDefinitions(ctx, ManagedDefinitionsOptions{
			Version: "synthetic-1", CacheDirectory: cache,
			Transport: managedTransport(func(*http.Request) (*http.Response, error) {
				cancel()
				return nil, context.Canceled
			}),
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-request cancellation = %v, want context.Canceled", err)
		}
	})
}

func TestLoadManagedDefinitionsRedactsSignedRedirects(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	if _, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", manifest, archive),
	}); err != nil {
		t.Fatal(err)
	}

	const secret = "signed-token-must-not-leak"
	manifestURL := "https://github.com/BumpyClock/hermes-definitions/releases/download/synthetic-1/manifest.json"
	base := managedReleaseTransport(t, "synthetic-1", manifest, archive)
	var rejectedHostCalls atomic.Int32
	redirecting := managedTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Hostname() == "untrusted.example" {
			rejectedHostCalls.Add(1)
			return nil, errors.New("redirect target was requested")
		}
		if request.URL.String() == manifestURL {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://user:" + secret + "@untrusted.example/private?token=" + secret + "#fragment"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    request,
			}, nil
		}
		return base.RoundTrip(request)
	})
	loaded, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache, Transport: redirecting,
	})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Warning == nil || strings.Contains(loaded.Warning.Error(), secret) || !strings.Contains(loaded.Warning.Error(), "untrusted.example/private") {
		t.Fatalf("unsafe redirect warning = %v", loaded.Warning)
	}
	var leakedURL *url.Error
	if errors.As(loaded.Warning, &leakedURL) {
		t.Fatalf("redirect warning exposes URL-bearing cause: %v", leakedURL)
	}
	if rejectedHostCalls.Load() != 0 {
		t.Fatal("unsafe redirect destination reached the transport")
	}

	_, err = LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: t.TempDir(), Transport: redirecting,
	})
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "untrusted.example/private") {
		t.Fatalf("unsafe redirect error = %v", err)
	}
	if errors.As(err, &leakedURL) {
		t.Fatalf("redirect error exposes URL-bearing cause: %v", leakedURL)
	}
}

func TestLoadManagedDefinitionsRejectsChangedKnownIdentity(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	if _, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", manifest, archive),
	}); err != nil {
		t.Fatal(err)
	}

	changedDigest := strings.Repeat("a", 64)
	changedManifest := bytes.ReplaceAll(manifest, []byte(`7e3ac7726f3a07bc60d6795798cd781d3b7dae90e4a7f8515ecd841131a4b3b2`), []byte(changedDigest))
	_, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", changedManifest, archive),
	})
	if err == nil || !strings.Contains(err.Error(), "changed known archive identity") {
		t.Fatalf("expected changed identity rejection, got %v", err)
	}
}

// A partial identity file fails its pin on every later startup, so the loader
// must only ever expose a complete one. A crash cannot be simulated, so these
// cases pin the observable contract of the write.
func TestLoadManagedDefinitionsRecordsOnlyCompleteIdentities(t *testing.T) {
	manifest, archive := managedBundle(t)
	digest := digestFromManifest(t, manifest)
	modes := map[string]func(cache string, transport http.RoundTripper) ManagedDefinitionsOptions{
		"pinned": func(cache string, transport http.RoundTripper) ManagedDefinitionsOptions {
			return ManagedDefinitionsOptions{Version: "synthetic-1", CacheDirectory: cache, Transport: transport}
		},
		"automatic": func(cache string, transport http.RoundTripper) ManagedDefinitionsOptions {
			return ManagedDefinitionsOptions{Automatic: true, CacheDirectory: cache, Transport: transport}
		},
	}
	online := map[string]http.RoundTripper{
		"pinned": managedReleaseTransport(t, "synthetic-1", manifest, archive),
		"automatic": managedAutomaticTransport(t, []automaticRelease{
			{tag: "synthetic-1", publishedAt: "2026-01-01T00:00:00Z", manifest: manifest, archive: archive},
		}),
	}
	offline := managedTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("publisher unreachable")
	})
	identityEntries := func(t *testing.T, cache string) []string {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(cache, "identities"))
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return names
	}
	// A crashed writer's leftover, named as the loader names its temporary files.
	const leftover = ".identity-123456.tmp"

	for mode, options := range modes {
		t.Run(mode+"/complete identity and no temporary file", func(t *testing.T) {
			cache := t.TempDir()
			if _, err := LoadManagedDefinitions(context.Background(), options(cache, online[mode])); err != nil {
				t.Fatal(err)
			}
			if got := identityEntries(t, cache); len(got) != 1 || got[0] != "synthetic-1.json" {
				t.Fatalf("identity entries = %v, want only synthetic-1.json", got)
			}
			data, err := os.ReadFile(filepath.Join(cache, "identities", "synthetic-1.json")) //nolint:gosec // The path is inside the test's temporary cache.
			if err != nil {
				t.Fatal(err)
			}
			var recorded struct {
				Version string `json:"version"`
				Digest  string `json:"digest"`
			}
			if err = json.Unmarshal(data, &recorded); err != nil || recorded.Version != "synthetic-1" || recorded.Digest != digest {
				t.Fatalf("recorded identity %q = %+v, err %v", data, recorded, err)
			}
		})

		t.Run(mode+"/crashed writer leftover is ignored", func(t *testing.T) {
			cache := t.TempDir()
			if err := os.MkdirAll(filepath.Join(cache, "identities"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cache, "identities", leftover), []byte(`{"version":"synth`), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadManagedDefinitions(context.Background(), options(cache, online[mode])); err != nil {
				t.Fatalf("online load beside a leftover: %v", err)
			}
			fallback, err := LoadManagedDefinitions(context.Background(), options(cache, offline))
			if err != nil || fallback.Digest != digest || fallback.UpdateStatus != "cache-after-failure" {
				t.Fatalf("offline load beside a leftover = %+v, err %v", fallback, err)
			}
		})

		t.Run(mode+"/failed write leaves no identity", func(t *testing.T) {
			cache := t.TempDir()
			identities := filepath.Join(cache, "identities")
			if err := os.MkdirAll(identities, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(identities, 0o500); err != nil { //nolint:gosec // The test denies writes to its own temporary directory.
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(identities, 0o700) }) //nolint:gosec // Restores the test's own temporary directory.
			if probe, err := os.CreateTemp(identities, "probe"); err == nil {
				_ = probe.Close()
				t.Skip("directory permissions do not deny writes here")
			}
			loaded, err := LoadManagedDefinitions(context.Background(), options(cache, online[mode]))
			if err == nil && loaded.CacheStatus == "activated" {
				t.Fatalf("load activated without recording its identity: %+v", loaded)
			}
			if got := identityEntries(t, cache); len(got) != 0 {
				t.Fatalf("failed identity write left %v", got)
			}
		})

		// An identity recorded while the archive downloads must not be replaced.
		t.Run(mode+"/identity recorded during download is kept", func(t *testing.T) {
			cache := t.TempDir()
			path := filepath.Join(cache, "identities", "synthetic-1.json")
			other := []byte(`{"version":"synthetic-1","digest":"` + strings.Repeat("a", 64) + `"}`)
			transport := managedTransport(func(request *http.Request) (*http.Response, error) {
				if strings.HasSuffix(request.URL.Path, ".tar") {
					if err := os.WriteFile(path, other, 0o600); err != nil {
						return nil, err
					}
				}
				return online[mode].RoundTrip(request)
			})
			_, err := LoadManagedDefinitions(context.Background(), options(cache, transport))
			if err == nil || !strings.Contains(err.Error(), "changed known archive identity") {
				t.Fatalf("load over a concurrently recorded identity = %v, want changed identity rejection", err)
			}
			if got, readErr := os.ReadFile(path); readErr != nil || !bytes.Equal(got, other) { //nolint:gosec // The path is inside the test's temporary cache.
				t.Fatalf("recorded identity = %q (err %v), want it unchanged", got, readErr)
			}
		})

		// Trusting a new download over an unreadable identity would bypass the
		// changed-digest rejection, so a damaged identity stays as it is.
		t.Run(mode+"/truncated identity is not replaced", func(t *testing.T) {
			cache := t.TempDir()
			if _, err := LoadManagedDefinitions(context.Background(), options(cache, online[mode])); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(cache, "identities", "synthetic-1.json")
			if err := os.Truncate(path, 10); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path) //nolint:gosec // The path is inside the test's temporary cache.
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := LoadManagedDefinitions(context.Background(), options(cache, online[mode]))
			if err == nil && loaded.CacheStatus == "activated" {
				t.Fatalf("load trusted a download over a truncated identity: %+v", loaded)
			}
			after, err := os.ReadFile(path) //nolint:gosec // The path is inside the test's temporary cache.
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("truncated identity changed from %q to %q (err %v)", before, after, err)
			}
		})
	}
}

func TestLoadManagedDefinitionsCancellationAndInvalidArchive(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := LoadManagedDefinitions(ctx, ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", manifest, archive),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v, want context.Canceled", err)
	}

	corrupt := append([]byte(nil), archive...)
	corrupt[len(corrupt)-1] = 1
	_, err = LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", manifest, corrupt),
	})
	if err == nil || !strings.Contains(err.Error(), "release archive") {
		t.Fatalf("expected archive rejection, got %v", err)
	}
}

func TestLoadManagedDefinitionsRejectsIncompatibleAndCorruptCache(t *testing.T) {
	manifest, archive := managedBundle(t)
	unsupported := bytes.Replace(manifest, []byte(`"metadata.text"`), []byte(`"unknown.aaaaa"`), 1)
	_, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: t.TempDir(),
		Transport: managedReleaseTransport(t, "synthetic-1", unsupported, archive),
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported required operation") {
		t.Fatalf("expected compatibility rejection, got %v", err)
	}

	cache := t.TempDir()
	if _, err = LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedReleaseTransport(t, "synthetic-1", manifest, archive),
	}); err != nil {
		t.Fatal(err)
	}
	digest := digestFromManifest(t, manifest)
	if err = os.WriteFile(filepath.Join(cache, "snapshots", "synthetic-1", digest, "bundle.tar"), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
		Version: "synthetic-1", CacheDirectory: cache,
		Transport: managedTransport(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("rate limited")
		}),
	})
	if err == nil || !strings.Contains(err.Error(), "no usable cached snapshot") {
		t.Fatalf("expected corrupted cache fatal error, got %v", err)
	}
}

// A damaged stored snapshot must not survive a successful download, or the next
// startup without the publisher has no intact cache to fall back to.
func TestLoadManagedDefinitionsRepairsDamagedCachedSnapshot(t *testing.T) {
	manifest, archive := managedBundle(t)
	digest := digestFromManifest(t, manifest)
	modes := map[string]func(cache string, transport http.RoundTripper) ManagedDefinitionsOptions{
		"pinned": func(cache string, transport http.RoundTripper) ManagedDefinitionsOptions {
			return ManagedDefinitionsOptions{Version: "synthetic-1", CacheDirectory: cache, Transport: transport}
		},
		"automatic": func(cache string, transport http.RoundTripper) ManagedDefinitionsOptions {
			return ManagedDefinitionsOptions{Automatic: true, CacheDirectory: cache, Transport: transport}
		},
	}
	online := map[string]http.RoundTripper{
		"pinned": managedReleaseTransport(t, "synthetic-1", manifest, archive),
		"automatic": managedAutomaticTransport(t, []automaticRelease{
			{tag: "synthetic-1", publishedAt: "2026-01-01T00:00:00Z", manifest: manifest, archive: archive},
		}),
	}
	offline := managedTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("publisher unreachable")
	})
	damages := map[string]func(t *testing.T, directory string){
		"truncated archive": func(t *testing.T, directory string) {
			if err := os.Truncate(filepath.Join(directory, "bundle.tar"), 1000); err != nil {
				t.Fatal(err)
			}
		},
		"missing archive": func(t *testing.T, directory string) {
			if err := os.Remove(filepath.Join(directory, "bundle.tar")); err != nil {
				t.Fatal(err)
			}
		},
		"truncated manifest": func(t *testing.T, directory string) {
			if err := os.Truncate(filepath.Join(directory, "manifest.json"), 100); err != nil {
				t.Fatal(err)
			}
		},
		"manifest for another digest": func(t *testing.T, directory string) {
			other := bytes.ReplaceAll(manifest, []byte(digest), []byte(strings.Repeat("a", 64)))
			if err := os.WriteFile(filepath.Join(directory, "manifest.json"), other, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"symlink outside the cache": func(t *testing.T, directory string) {
			outside := t.TempDir()
			sentinel := filepath.Join(outside, "bundle.tar")
			if err := os.WriteFile(sentinel, []byte("outside"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(directory); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, directory); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			t.Cleanup(func() {
				entries, err := os.ReadDir(outside)
				got, readErr := os.ReadFile(sentinel) //nolint:gosec // The test created this file in its own temporary directory.
				if err != nil || len(entries) != 1 || readErr != nil || string(got) != "outside" {
					t.Errorf("repair wrote outside the cache: entries %v, sentinel %q", entries, got)
				}
			})
		},
	}
	for mode, options := range modes {
		for name, damage := range damages {
			t.Run(mode+"/"+name, func(t *testing.T) {
				cache := t.TempDir()
				if _, err := LoadManagedDefinitions(context.Background(), options(cache, online[mode])); err != nil {
					t.Fatal(err)
				}
				directory := filepath.Join(cache, "snapshots", "synthetic-1", digest)
				damage(t, directory)

				repaired, err := LoadManagedDefinitions(context.Background(), options(cache, online[mode]))
				if err != nil {
					t.Fatalf("online load over damaged cache: %v", err)
				}
				if repaired.Snapshot == nil || repaired.Digest != digest || repaired.CacheStatus != "activated" || repaired.Warning != nil {
					t.Fatalf("online load over damaged cache = %+v", repaired)
				}
				for file, want := range map[string][]byte{"bundle.tar": archive, "manifest.json": manifest} {
					got, readErr := os.ReadFile(filepath.Join(directory, file)) //nolint:gosec // The path is inside the test's temporary cache.
					if readErr != nil || !bytes.Equal(got, want) {
						t.Fatalf("stored %s after repair: %d bytes, err %v; want the %d validated bytes", file, len(got), readErr, len(want))
					}
				}
				entries, err := os.ReadDir(filepath.Join(cache, "snapshots", "synthetic-1"))
				if err != nil || len(entries) != 1 || entries[0].Name() != digest {
					t.Fatalf("snapshot entries after repair = %v, err %v; want only %s", entries, err, digest)
				}

				fallback, err := LoadManagedDefinitions(context.Background(), options(cache, offline))
				if err != nil {
					t.Fatalf("offline load after repair: %v", err)
				}
				if fallback.Snapshot == nil || fallback.Digest != digest || fallback.UpdateStatus != "cache-after-failure" || fallback.Warning == nil {
					t.Fatalf("offline load after repair = %+v", fallback)
				}
			})
		}
	}
}

func TestLoadManagedDefinitionsConcurrentPinnedStartup(t *testing.T) {
	manifest, archive := managedBundle(t)
	cache := t.TempDir()
	var calls atomic.Int32
	transport := managedReleaseTransport(t, "synthetic-1", manifest, archive)
	counted := managedTransport(func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		return transport.RoundTrip(request)
	})
	const workers = 8
	results := make(chan *ManagedDefinitions, workers)
	failures := make(chan error, workers)
	var wait sync.WaitGroup
	for range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			loaded, err := LoadManagedDefinitions(context.Background(), ManagedDefinitionsOptions{
				Version: "synthetic-1", CacheDirectory: cache, Transport: counted,
			})
			if err != nil {
				failures <- err
				return
			}
			results <- loaded
		}()
	}
	wait.Wait()
	close(failures)
	close(results)
	for err := range failures {
		t.Error(err)
	}
	var digest string
	for loaded := range results {
		if loaded.Snapshot == nil || loaded.Digest == "" {
			t.Errorf("invalid concurrent outcome: %+v", loaded)
			continue
		}
		if digest == "" {
			digest = loaded.Digest
		} else if loaded.Digest != digest {
			t.Errorf("inconsistent digest %q, want %q", loaded.Digest, digest)
		}
	}
	if calls.Load() == 0 {
		t.Fatal("managed startup did not acquire the pinned release")
	}
	entries, err := os.ReadDir(filepath.Join(cache, "snapshots", "synthetic-1"))
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("expected one atomically activated snapshot, entries=%v err=%v", entries, err)
	}
}

type managedTransport func(*http.Request) (*http.Response, error)

func (f managedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type automaticRelease struct {
	tag, publishedAt  string
	draft, prerelease bool
	manifest, archive []byte
}

const automaticReleasePageSize = 50

func managedAutomaticTransport(t *testing.T, releases []automaticRelease) http.RoundTripper {
	t.Helper()
	type asset struct {
		Name string `json:"name"`
		Size int    `json:"size"`
		URL  string `json:"browser_download_url"`
	}
	type descriptor struct {
		TagName     string  `json:"tag_name"`
		Draft       bool    `json:"draft"`
		Prerelease  bool    `json:"prerelease"`
		PublishedAt string  `json:"published_at"`
		Assets      []asset `json:"assets"`
	}
	descriptors := make([]descriptor, len(releases))
	bodies := map[string][]byte{}
	for i, release := range releases {
		descriptors[i] = descriptor{TagName: release.tag, Draft: release.draft, Prerelease: release.prerelease, PublishedAt: release.publishedAt}
		if release.manifest != nil {
			manifestURL := "https://github.com/BumpyClock/hermes-definitions/releases/download/" + release.tag + "/manifest.json"
			digest := digestFromManifest(t, release.manifest)
			archiveName := "definitions-" + manifestVersion(t, release.manifest) + "-" + digest + ".tar"
			archiveURL := "https://github.com/BumpyClock/hermes-definitions/releases/download/" + release.tag + "/" + archiveName
			descriptors[i].Assets = []asset{
				{Name: "manifest.json", Size: len(release.manifest), URL: manifestURL},
				{Name: archiveName, Size: len(release.archive), URL: archiveURL},
			}
			bodies[manifestURL], bodies[archiveURL] = release.manifest, release.archive
		}
	}
	return managedTransport(func(request *http.Request) (*http.Response, error) {
		var body []byte
		switch request.URL.String() {
		case "https://api.github.com/repos/BumpyClock/hermes-definitions/releases?per_page=50&page=1":
			var err error
			body, err = json.Marshal(descriptors[:min(automaticReleasePageSize, len(descriptors))])
			if err != nil {
				return nil, err
			}
		case "https://api.github.com/repos/BumpyClock/hermes-definitions/releases?per_page=50&page=2":
			var err error
			if len(descriptors) > automaticReleasePageSize {
				body, err = json.Marshal(descriptors[automaticReleasePageSize:])
			} else {
				body, err = json.Marshal([]descriptor{})
			}
			if err != nil {
				return nil, err
			}
		default:
			var ok bool
			body, ok = bodies[request.URL.String()]
			if !ok {
				return nil, fmt.Errorf("unexpected automatic managed request %s", request.URL)
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})
}

func automaticManifest(t *testing.T, manifest []byte, version string) []byte {
	t.Helper()
	return bytes.ReplaceAll(manifest, []byte("synthetic-1"), []byte(version))
}

func manifestVersion(t *testing.T, manifest []byte) string {
	t.Helper()
	const prefix = `"version":"`
	start := bytes.Index(manifest, []byte(prefix))
	if start < 0 {
		t.Fatal("manifest has no version")
	}
	start += len(prefix)
	end := bytes.IndexByte(manifest[start:], '"')
	if end < 0 {
		t.Fatal("manifest version is unterminated")
	}
	return string(manifest[start : start+end])
}

type deadlineBody struct{}

func (deadlineBody) Read([]byte) (int, error) { return 0, context.DeadlineExceeded }

func managedDeadlineBodyTransport(t *testing.T, version string, manifest, archive []byte) http.RoundTripper {
	t.Helper()
	base := managedReleaseTransport(t, version, manifest, archive)
	manifestURL := "https://github.com/BumpyClock/hermes-definitions/releases/download/" + version + "/manifest.json"
	return managedTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.String() == manifestURL {
			return &http.Response{
				StatusCode: http.StatusOK, Header: make(http.Header),
				Body: io.NopCloser(deadlineBody{}), Request: request,
			}, nil
		}
		return base.RoundTrip(request)
	})
}

func managedReleaseTransport(t *testing.T, version string, manifest, archive []byte) http.RoundTripper {
	t.Helper()
	manifestURL := "https://github.com/BumpyClock/hermes-definitions/releases/download/" + version + "/manifest.json"
	archiveName := "definitions-" + version + "-" + digestFromManifest(t, manifest) + ".tar"
	archiveURL := "https://github.com/BumpyClock/hermes-definitions/releases/download/" + version + "/" + archiveName
	descriptor := fmt.Sprintf(`{"tag_name":%q,"draft":false,"prerelease":false,"assets":[{"name":"manifest.json","size":%d,"browser_download_url":%q},{"name":%q,"size":%d,"browser_download_url":%q}]}`,
		version, len(manifest), manifestURL, archiveName, len(archive), archiveURL)
	return managedTransport(func(request *http.Request) (*http.Response, error) {
		var body []byte
		switch request.URL.String() {
		case "https://api.github.com/repos/BumpyClock/hermes-definitions/releases/tags/" + version:
			body = []byte(descriptor)
		case manifestURL:
			body = manifest
		case archiveURL:
			body = archive
		default:
			return nil, fmt.Errorf("unexpected managed request %s", request.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    request,
		}, nil
	})
}

func digestFromManifest(t *testing.T, manifest []byte) string {
	t.Helper()
	const prefix = `"sha256":"`
	start := bytes.Index(manifest, []byte(prefix))
	if start < 0 {
		t.Fatal("manifest has no archive digest")
	}
	start += len(prefix)
	if len(manifest) < start+64 {
		t.Fatal("manifest archive digest is truncated")
	}
	return string(manifest[start : start+64])
}

func managedBundle(t *testing.T) ([]byte, []byte) {
	t.Helper()
	manifest, err := os.ReadFile("internal/definitionbundle/testdata/pinned/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile("internal/definitionbundle/testdata/pinned/bundle.tar")
	if err != nil {
		t.Fatal(err)
	}
	return manifest, archive
}
