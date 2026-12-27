package wrapped

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// These tests need a disposable Postgres database: SKYCRYPT_TEST_WRAPPED_DATABASE_URL is wiped before each run.
func testPool(t *testing.T) (context.Context, *pgxpool.Pool, string) {
	t.Helper()
	url := os.Getenv("SKYCRYPT_TEST_WRAPPED_DATABASE_URL")
	if url == "" {
		t.Skip("SKYCRYPT_TEST_WRAPPED_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := createTables(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// Starting again on existing tables must change nothing.
	if err := createTables(ctx, pool); err != nil {
		t.Fatal(err)
	}
	Use(pool)
	t.Cleanup(func() { Use(nil); pool.Close() })
	return ctx, pool, url
}

var testProfile = [16]byte{1}

func saveWheat(ctx context.Context, player byte, at time.Time, n int64) error {
	return Save(ctx, testProfile, 0, map[[16]byte]Record{{player}: wheat(at, n)})
}

func TestSaveConcurrently(t *testing.T) {
	ctx, _, _ := testPool(t)
	march := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			// 1 to 40 hours before March for even i, after it for odd i.
			at := march.Add(time.Duration(i+1) * time.Hour)
			if i%2 == 0 {
				at = march.Add(-time.Duration(i+1) * time.Hour)
			}
			if err := saveWheat(ctx, 1, at, int64(1000+i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for month, want := range map[time.Month]int64{2: 1038, 3: 1000, 4: 1039, 12: 1039} {
		records, err := Load(ctx, testProfile, time.Date(2027, month, 1, 0, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if got := wheatOf(records[[16]byte{1}]); got != want {
			t.Errorf("%v has %d, want %d", month, got, want)
		}
	}
}

func TestSnapshotsCantBeDeleted(t *testing.T) {
	ctx, pool, _ := testPool(t)
	if err := saveWheat(ctx, 1, firstDay, 5); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`DELETE FROM snapshots`, `TRUNCATE snapshots`} {
		if _, err := pool.Exec(ctx, query); err == nil {
			t.Errorf("%s worked", query)
		}
	}
}

func TestDroppedTablesComeBack(t *testing.T) {
	ctx, pool, url := testPool(t)
	if _, err := pool.Exec(ctx, `DROP TABLE snapshots, state`); err != nil {
		t.Fatal(err)
	}
	if _, err := heal(ctx, url); err != nil {
		t.Fatal(err)
	}
	if err := saveWheat(ctx, 1, firstDay, 5); err != nil {
		t.Errorf("saving after the tables were dropped: %v", err)
	}
}

func TestOneCopyAtATime(t *testing.T) {
	ctx, _, _ := testPool(t)
	release, ok, err := LockCopy(ctx)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, second, err := LockCopy(ctx); err != nil || second {
		t.Errorf("a second copy started: %v, %v", second, err)
	}
	release()
	release, ok, err = LockCopy(ctx)
	if err != nil || !ok {
		t.Fatalf("the lock wasn't released: %v, %v", ok, err)
	}
	release()
}

func TestSizeMilestonesArePostedOnce(t *testing.T) {
	ctx, pool, _ := testPool(t)
	var posts []string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		posts = append(posts, string(body))
	}))
	defer server.Close()
	t.Setenv("DISCORD_WEBHOOK", server.URL)
	if err := saveWheat(ctx, 1, firstDay, 5); err != nil {
		t.Fatal(err)
	}

	// An empty database is about 8 MB.
	for _, milestone := range []int64{1 << 40, 5 << 20, 5 << 20, 1 << 20} {
		if err := reportSize(ctx, pool, milestone); err != nil {
			t.Fatal(err)
		}
	}
	if len(posts) != 2 || !strings.Contains(posts[0], "holds **1** player snapshots") {
		t.Errorf("got %d messages, want one per milestone: %v", len(posts), posts)
	}
}
