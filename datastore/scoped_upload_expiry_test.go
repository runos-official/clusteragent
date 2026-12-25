package datastore

import (
	"os"
	"testing"
	"time"
)

// A binding may carry an expiry with nanoseconds. PostgreSQL stores
// microseconds, so the stored expiry and the one in the binding text differ
// after the write. The token must still read back.
func testScopedUploadTokenWithNanosecondExpiry(t *testing.T) {
	t.Helper()
	for name, fraction := range map[string]time.Duration{
		"rounds down":     123456 * time.Microsecond,
		"below a half":    123456*time.Microsecond + 100,
		"above a half":    123456*time.Microsecond + 900,
		"end of a second": time.Second - 1,
	} {
		t.Run(name, func(t *testing.T) {
			created := time.Now().UTC().Truncate(time.Second)
			expires := created.Add(5*time.Minute + fraction)
			binding := testUploadAuthorityBinding(created)
			binding.ExpiresAt = expires.Format(time.RFC3339Nano)
			raw := "nanosecond-expiry-" + name
			if err := CreateScopedUploadToken(raw, "app-"+binding.AppID, binding.UploadID, "", nil, expires, binding, "00000000-0000-4000-8000-000000000004"); err != nil {
				t.Fatalf("CreateScopedUploadToken: %v", err)
			}
			got, err := GetUploadableToken(raw)
			if err != nil {
				t.Fatalf("the token that was just created is refused: %v", err)
			}
			if got.ExpiresAt.After(expires) {
				t.Errorf("the stored expiry %v is after the one of the binding %v", got.ExpiresAt, expires)
			}
			if got.AuthorizationBinding.ExpiresAt != binding.ExpiresAt {
				t.Errorf("the binding text changed to %q", got.AuthorizationBinding.ExpiresAt)
			}
		})
	}
}

func TestScopedUploadTokenWithNanosecondExpiry(t *testing.T) {
	setupTestDB(t)
	testScopedUploadTokenWithNanosecondExpiry(t)
}

func TestScopedUploadTokenWithNanosecondExpiry_Postgres(t *testing.T) {
	dsn := os.Getenv("CLUSTERAGENT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("CLUSTERAGENT_TEST_POSTGRES_DSN not set; skipping the PostgreSQL-backed expiry test")
	}
	setupPostgresTestDB(t, dsn)
	testScopedUploadTokenWithNanosecondExpiry(t)
}

// One microsecond is the precision of the column. A larger difference is
// another expiry, and is refused.
func TestScopedUploadExpiryMatchesToTheMicrosecond(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Second)
	expires := created.Add(5*time.Minute + 123456*time.Microsecond)
	binding := testUploadAuthorityBinding(created)
	binding.ExpiresAt = expires.Add(789).Format(time.RFC3339Nano)
	for difference, ok := range map[time.Duration]bool{
		0: true, 789: true, -time.Nanosecond: false, time.Microsecond: false, -time.Microsecond: false, time.Second: false,
	} {
		err := ValidateScopedUploadTarget(binding, "app-"+binding.AppID, binding.UploadID, expires.Add(difference))
		if (err == nil) != ok {
			t.Errorf("token expiry %v from the stored one: error = %v, want accepted = %v", difference, err, ok)
		}
	}
}
