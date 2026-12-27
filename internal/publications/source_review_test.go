package publications

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestSourceReviews(t *testing.T) {
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	var database string

	if err := db.Raw("SELECT current_database()").
		Scan(&database).Error; err != nil {
		t.Fatal(err)
	}

	if database != "optiligne_test" {
		t.Fatalf("refusing database %q", database)
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	mustExec := func(query string, args ...any) {
		t.Helper()

		if err := tx.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}

	schema := fmt.Sprintf(
		"test_source_reviews_%d",
		time.Now().UnixNano(),
	)

	mustExec("CREATE SCHEMA " + schema)
	mustExec("SET LOCAL search_path TO " + schema)

	mustExec(`
        CREATE TABLE networks (
            id varchar(32) PRIMARY KEY
        )
    `)

	mustExec(`
        CREATE TABLE feed_versions (
            id varchar(32) PRIMARY KEY,
            network_id varchar(32) REFERENCES networks(id),
            checksum varchar(128) NOT NULL,
            active boolean NOT NULL DEFAULT false
        )
    `)

	mustExec(`
        INSERT INTO networks (id)
        VALUES ('network-rge'), ('network-casas')
    `)

	mustExec(`
        INSERT INTO feed_versions (
            id, network_id, checksum, active
        )
        VALUES
            ('source-1', 'network-rge', 'checksum-1', false),
            ('source-2', 'network-rge', 'checksum-2', false),
            ('source-3', 'network-rge', 'checksum-3', true),
            ('source-4', 'network-casas', 'checksum-4', false)
    `)

	if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatal(err)
	}

	repo := NewRepository(tx)
	ctx := context.Background()

	input := SourceReviewInput{
		NetworkID:        "network-rge",
		VersionID:        "source-1",
		ExpectedChecksum: "checksum-1",
		Status:           models.FeedSourceApproved,
		ReviewedBy:       "admin-1",
		Reason:           "Provider archive verified",
	}

	assertError := func(
		t *testing.T,
		in SourceReviewInput,
		expected error,
	) {
		t.Helper()

		_, err := repo.ReviewSource(ctx, in)

		if !errors.Is(err, expected) {
			t.Fatalf("expected %v, got %v", expected, err)
		}
	}

	t.Run("read_unverified_source", func(t *testing.T) {
		source, err := repo.GetSource(
			ctx, "network-rge", "source-1",
		)

		if err != nil {
			t.Fatal(err)
		}

		if source.ReviewStatus != models.FeedSourceUnverified ||
			source.Checksum != "checksum-1" ||
			source.Kind != models.FeedVersionOfficial ||
			source.ReviewedBy != nil {
			t.Fatalf("unexpected source: %+v", source)
		}
	})

	t.Run("read_wrong_network", func(t *testing.T) {
		_, err := repo.GetSource(
			ctx, "network-casas", "source-1",
		)

		if !errors.Is(err, ErrSourceNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_unknown_network", func(t *testing.T) {
		in := input
		in.NetworkID = "unknown"

		assertError(t, in, ErrNetworkNotFound)
	})

	t.Run("reject_wrong_network", func(t *testing.T) {
		in := input
		in.NetworkID = "network-casas"

		assertError(t, in, ErrSourceNotFound)
	})

	t.Run("reject_wrong_checksum", func(t *testing.T) {
		in := input
		in.ExpectedChecksum = "wrong-checksum"

		assertError(t, in, ErrChecksumConflict)
	})

	t.Run("reject_active_source", func(t *testing.T) {
		in := input
		in.VersionID = "source-3"
		in.ExpectedChecksum = "checksum-3"

		assertError(t, in, ErrActiveSource)
	})

	t.Run("reject_invalid_status", func(t *testing.T) {
		in := input
		in.Status = models.FeedSourceUnverified

		assertError(t, in, ErrInvalidSourceReview)
	})

	t.Run("reject_empty_author", func(t *testing.T) {
		in := input
		in.ReviewedBy = ""

		assertError(t, in, ErrInvalidSourceReview)
	})

	t.Run("reject_empty_reason", func(t *testing.T) {
		in := input
		in.Reason = "   "

		assertError(t, in, ErrInvalidSourceReview)
	})

	t.Run("no_reviews_after_rejections", func(t *testing.T) {
		var count int64

		if err := tx.Table("network_feed_source_reviews").
			Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		if count != 0 {
			t.Fatalf("expected zero reviews, got %d", count)
		}
	})

	t.Run("approve_source", func(t *testing.T) {
		source, err := repo.ReviewSource(ctx, input)
		if err != nil {
			t.Fatal(err)
		}

		if source.ReviewStatus != models.FeedSourceApproved ||
			source.ReviewedBy == nil ||
			*source.ReviewedBy != "admin-1" ||
			source.ReviewReason == nil ||
			*source.ReviewReason != input.Reason ||
			source.ReviewedAt == nil ||
			source.Active {
			t.Fatalf("unexpected source: %+v", source)
		}
	})

	t.Run("reject_second_review", func(t *testing.T) {
		assertError(t, input, ErrSourceAlreadyReviewed)
	})

	t.Run("classify_test_source", func(t *testing.T) {
		in := input
		in.VersionID = "source-2"
		in.ExpectedChecksum = "checksum-2"
		in.Status = models.FeedSourceTest
		in.Reason = "Synthetic conflict test"

		source, err := repo.ReviewSource(ctx, in)
		if err != nil {
			t.Fatal(err)
		}

		if source.ReviewStatus != models.FeedSourceTest {
			t.Fatalf("unexpected source: %+v", source)
		}

		in.Status = models.FeedSourceApproved

		assertError(t, in, ErrSourceAlreadyReviewed)
	})

	t.Run("reject_effective_version", func(t *testing.T) {
		mustExec(`
            INSERT INTO feed_versions (
                id, network_id, checksum, source_version_id
            )
            VALUES (
                'effective-1', 'network-rge',
                'effective-checksum', 'source-1'
            )
        `)

		in := input
		in.VersionID = "effective-1"
		in.ExpectedChecksum = "effective-checksum"

		assertError(t, in, ErrNotOfficialSource)
	})

	t.Run("preserve_official_data", func(t *testing.T) {
		source, err := repo.GetSource(
			ctx, "network-rge", "source-1",
		)

		if err != nil {
			t.Fatal(err)
		}

		if source.Checksum != "checksum-1" ||
			source.Active ||
			source.Kind != models.FeedVersionOfficial {
			t.Fatalf("official source modified: %+v", source)
		}

		var count int64

		if err := tx.Table("network_feed_source_reviews").
			Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		if count != 2 {
			t.Fatalf("expected 2 reviews, got %d", count)
		}
	})
}
