package instructions

import (
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/runos-official/clusteragent/commons"
	"github.com/runos-official/clusteragent/datastore"
)

func instructionBinding() datastore.UploadAuthorityBinding {
	now := time.Now().UTC().Truncate(time.Second)
	return datastore.UploadAuthorityBinding{
		Version:   datastore.UploadAuthorityBindingVersion,
		BindingID: "00000000-0000-4000-8000-000000000002",
		Credential: datastore.CredentialReference{
			Version:              datastore.CredentialReferenceVersion,
			CredentialType:       "account_api_key",
			CredentialID:         "key-fixture",
			PrincipalKind:        "account_api_key",
			PrincipalID:          "key-fixture",
			CustodialAccountID:   "accta",
			LegacyClassification: "none",
		},
		AccountID:     "accta",
		ClusterID:     "abc",
		AppID:         "appaa",
		Action:        "apps.deploy",
		Scope:         "acct/accta/cluster/abc/ns/app-appaa/app/appaa",
		UploadID:      "00000000-0000-4000-8000-000000000003",
		Purpose:       datastore.PurposeUpload,
		DecisionID:    "decision-fixture",
		PolicyVersion: 12,
		CreatedAt:     now.Format(time.RFC3339),
		ExpiresAt:     now.Add(5 * time.Minute).Format(time.RFC3339),
	}
}

func TestCreateCLIDeployToken_SelectsLegacyOrScopedStorage(t *testing.T) {
	originalLegacy := createUploadToken
	originalScoped := createScopedUploadToken
	t.Cleanup(func() {
		createUploadToken = originalLegacy
		createScopedUploadToken = originalScoped
	})

	t.Run("legacy omission", func(t *testing.T) {
		legacyCalls := 0
		scopedCalls := 0
		createUploadToken = func(string, string, string, string, []datastore.BuildArg, time.Time) error {
			legacyCalls++
			return nil
		}
		createScopedUploadToken = func(string, string, string, string, []datastore.BuildArg, time.Time, datastore.UploadAuthorityBinding, string) error {
			scopedCalls++
			return nil
		}
		payload, err := commons.JsonB64Encode(CreateCLIDeployTokenRequest{OSID: "appaa", CliUploadID: "legacy-upload"})
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		_, response, err := CreateCLIDeployToken(payload)
		if err != nil {
			t.Fatalf("CreateCLIDeployToken: %v", err)
		}
		var decoded CreateCLIDeployTokenResponse
		if err := commons.JsonB64Decode(response, &decoded); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if !decoded.Success || legacyCalls != 1 || scopedCalls != 0 {
			t.Fatalf("success=%v legacyCalls=%d scopedCalls=%d", decoded.Success, legacyCalls, scopedCalls)
		}
	})

	t.Run("explicit scoped binding", func(t *testing.T) {
		legacyCalls := 0
		scopedCalls := 0
		binding := instructionBinding()
		createUploadToken = func(string, string, string, string, []datastore.BuildArg, time.Time) error {
			legacyCalls++
			return nil
		}
		const durableJobID = "00000000-0000-4000-8000-000000000005"
		createScopedUploadToken = func(_ string, appID, uploadID, _ string, _ []datastore.BuildArg, _ time.Time, got datastore.UploadAuthorityBinding, gotDurableJobID string) error {
			scopedCalls++
			if appID != "app-"+binding.AppID || uploadID != binding.UploadID || got.BindingID != binding.BindingID {
				t.Fatalf("scoped store received wrong target or binding: app=%q upload=%q binding=%q", appID, uploadID, got.BindingID)
			}
			if gotDurableJobID != durableJobID {
				t.Fatalf("scoped store received durableJobID = %q, want %q", gotDurableJobID, durableJobID)
			}
			return nil
		}
		payload, err := commons.JsonB64Encode(CreateCLIDeployTokenRequest{
			OSID:                        "app-" + binding.AppID,
			CliUploadID:                 binding.UploadID,
			ExpirySeconds:               300,
			AuthorizationClassification: datastore.AuthorizationScoped,
			AuthorizationBinding:        &binding,
			DurableJobID:                durableJobID,
		})
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		_, response, err := CreateCLIDeployToken(payload)
		if err != nil {
			t.Fatalf("CreateCLIDeployToken: %v", err)
		}
		var decoded CreateCLIDeployTokenResponse
		if err := commons.JsonB64Decode(response, &decoded); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if !decoded.Success || legacyCalls != 0 || scopedCalls != 1 {
			t.Fatalf("success=%v legacyCalls=%d scopedCalls=%d message=%q", decoded.Success, legacyCalls, scopedCalls, decoded.Message)
		}
	})
}

func TestCreateCLIDeployToken_RejectsAmbiguousAuthorization(t *testing.T) {
	binding := instructionBinding()
	tests := []CreateCLIDeployTokenRequest{
		{OSID: "app-" + binding.AppID, CliUploadID: binding.UploadID, AuthorizationBinding: &binding},
		{OSID: "app-" + binding.AppID, CliUploadID: binding.UploadID, AuthorizationClassification: datastore.AuthorizationScoped},
		{OSID: "app-" + binding.AppID, CliUploadID: binding.UploadID, AuthorizationClassification: datastore.AuthorizationLegacy, AuthorizationBinding: &binding},
		{OSID: "app-" + binding.AppID, CliUploadID: binding.UploadID, AuthorizationClassification: "implicit", AuthorizationBinding: &binding},
		{Purpose: datastore.PurposeBuildImage, Repo: "fixture-repo", Tags: []string{"latest"}, AuthorizationClassification: datastore.AuthorizationScoped, AuthorizationBinding: &binding},
	}
	for i, req := range tests {
		payload, err := commons.JsonB64Encode(req)
		if err != nil {
			t.Fatalf("case %d encode request: %v", i, err)
		}
		_, response, err := CreateCLIDeployToken(payload)
		if err != nil {
			t.Fatalf("case %d CreateCLIDeployToken: %v", i, err)
		}
		var decoded CreateCLIDeployTokenResponse
		if err := commons.JsonB64Decode(response, &decoded); err != nil {
			t.Fatalf("case %d decode response: %v", i, err)
		}
		if decoded.Success {
			t.Fatalf("case %d accepted ambiguous authorization", i)
		}
	}
}

// TestCreateCLIDeployToken_BuildImagePersistsHarborOsid pins story 338
// criterion 6(a): a build_image request that names harborOsid stores it on
// the token row so the upload path can compare it later. A request that
// omits the field (legacy caller) persists an empty identity, which the
// upload path treats as the explicit legacy branch (criterion 6(d)).
func TestCreateCLIDeployToken_BuildImagePersistsHarborOsid(t *testing.T) {
	original := createBuildImageToken
	t.Cleanup(func() { createBuildImageToken = original })

	var gotHarborOsid string
	var called bool
	createBuildImageToken = func(_ string, _ string, _ string, _ []string, harborOsid, _ string, _ []datastore.BuildArg, _ time.Time) error {
		called = true
		gotHarborOsid = harborOsid
		return nil
	}

	req := CreateCLIDeployTokenRequest{
		Purpose:    datastore.PurposeBuildImage,
		Repo:       "fixture-repo",
		Tags:       []string{"latest"},
		HarborOsid: "harbor-locked-1",
	}
	payload, err := commons.JsonB64Encode(req)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	_, response, err := CreateCLIDeployToken(payload)
	if err != nil {
		t.Fatalf("CreateCLIDeployToken: %v", err)
	}
	var decoded CreateCLIDeployTokenResponse
	if err := commons.JsonB64Decode(response, &decoded); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !decoded.Success {
		t.Fatalf("request refused: %s", decoded.Message)
	}
	if !called {
		t.Fatal("createBuildImageToken was not called")
	}
	if gotHarborOsid != "harbor-locked-1" {
		t.Fatalf("harborOsid passed to storage = %q, want harbor-locked-1", gotHarborOsid)
	}

	// A request with no harborOsid (legacy caller, or any caller that
	// predates this field) must store an empty identity, not fail and not
	// invent one.
	legacyReq := CreateCLIDeployTokenRequest{Purpose: datastore.PurposeBuildImage, Repo: "fixture-repo", Tags: []string{"latest"}}
	payload, err = commons.JsonB64Encode(legacyReq)
	if err != nil {
		t.Fatalf("encode legacy request: %v", err)
	}
	if _, _, err := CreateCLIDeployToken(payload); err != nil {
		t.Fatalf("CreateCLIDeployToken(legacy): %v", err)
	}
	if gotHarborOsid != "" {
		t.Fatalf("legacy request harborOsid = %q, want empty", gotHarborOsid)
	}
}

// TestCreateCLIDeployToken_HarborOsidPresenceMatrix pins review finding
// 1079: criterion 6(d)'s explicit legacy branch belongs ONLY to a request
// that OMITS harborOsid. A request that sends it as JSON null or as an
// empty string is present-but-invalid and must be refused, never silently
// treated as legacy. encoding/json's omitempty tag cannot produce null or
// ""-valued JSON from the typed struct, so these payloads are built by
// hand to exercise the raw decode path a real caller's JSON would take.
func TestCreateCLIDeployToken_HarborOsidPresenceMatrix(t *testing.T) {
	original := createBuildImageToken
	t.Cleanup(func() { createBuildImageToken = original })

	var called bool
	var gotHarborOsid string
	createBuildImageToken = func(_ string, _ string, _ string, _ []string, harborOsid, _ string, _ []datastore.BuildArg, _ time.Time) error {
		called = true
		gotHarborOsid = harborOsid
		return nil
	}

	cases := []struct {
		name        string
		rawJSON     string
		wantSuccess bool
		wantCalled  bool
		wantOsid    string
	}{
		{
			name:        "omitted key is the explicit legacy branch",
			rawJSON:     `{"purpose":"build_image","repo":"fixture-repo","tags":["latest"]}`,
			wantSuccess: true,
			wantCalled:  true,
			wantOsid:    "",
		},
		{
			name:        "explicit null is refused, not legacy",
			rawJSON:     `{"purpose":"build_image","repo":"fixture-repo","tags":["latest"],"harborOsid":null}`,
			wantSuccess: false,
			wantCalled:  false,
		},
		{
			name:        "explicit empty string is refused, not legacy",
			rawJSON:     `{"purpose":"build_image","repo":"fixture-repo","tags":["latest"],"harborOsid":""}`,
			wantSuccess: false,
			wantCalled:  false,
		},
		{
			// The typed decode takes these names too (FCR 2521).
			name:        "null under another letter case is refused",
			rawJSON:     `{"purpose":"build_image","repo":"fixture-repo","tags":["latest"],"HarborOsid":null}`,
			wantSuccess: false,
			wantCalled:  false,
		},
		{
			name:        "an empty string under another letter case is refused",
			rawJSON:     `{"purpose":"build_image","repo":"fixture-repo","tags":["latest"],"harborOSID":""}`,
			wantSuccess: false,
			wantCalled:  false,
		},
		{
			name:        "a valid identity under another letter case is stored",
			rawJSON:     `{"purpose":"build_image","repo":"fixture-repo","tags":["latest"],"harborOSID":"harbor-locked-1"}`,
			wantSuccess: true,
			wantCalled:  true,
			wantOsid:    "harbor-locked-1",
		},
		{
			name:        "a valid present identity is accepted and stored",
			rawJSON:     `{"purpose":"build_image","repo":"fixture-repo","tags":["latest"],"harborOsid":"harbor-locked-1"}`,
			wantSuccess: true,
			wantCalled:  true,
			wantOsid:    "harbor-locked-1",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			called = false
			gotHarborOsid = ""
			payload := base64.StdEncoding.EncodeToString([]byte(c.rawJSON))

			_, response, err := CreateCLIDeployToken(payload)
			if err != nil {
				t.Fatalf("CreateCLIDeployToken: %v", err)
			}
			var decoded CreateCLIDeployTokenResponse
			if err := commons.JsonB64Decode(response, &decoded); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if decoded.Success != c.wantSuccess {
				t.Fatalf("Success = %v, want %v (message %q)", decoded.Success, c.wantSuccess, decoded.Message)
			}
			if called != c.wantCalled {
				t.Fatalf("createBuildImageToken called = %v, want %v", called, c.wantCalled)
			}
			if c.wantCalled && gotHarborOsid != c.wantOsid {
				t.Fatalf("stored harborOsid = %q, want %q", gotHarborOsid, c.wantOsid)
			}
		})
	}
}

func TestCreateCLIDeployToken_ScopedPurposeAndExpiry(t *testing.T) {
	originalScoped := createScopedUploadToken
	t.Cleanup(func() { createScopedUploadToken = originalScoped })
	const durableJobID = "7e57ed00-0000-4000-8000-000000000001"
	tests := []struct {
		name          string
		purpose       string
		expirySeconds int
		delay         time.Duration
		wantSuccess   bool
	}{
		{name: "default purpose", wantSuccess: true},
		{name: "fractional expiry", delay: time.Millisecond, wantSuccess: true},
		{name: "upload purpose", purpose: datastore.PurposeUpload, expirySeconds: 300, wantSuccess: true},
		{name: "pull purpose", purpose: datastore.PurposePull},
		{name: "unknown purpose", purpose: "other"},
		{name: "shorter request expiry", expirySeconds: 60},
		{name: "longer request expiry", expirySeconds: 600},
		{name: "negative request expiry", expirySeconds: -1},
		{name: "excessive request expiry", expirySeconds: 3601},
		{name: "delayed request", expirySeconds: 300, delay: time.Minute, wantSuccess: true},
		{name: "expired binding", delay: 6 * time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			binding := instructionBinding()
			createdAt := time.Now().UTC().Truncate(time.Second).Add(-tc.delay)
			binding.CreatedAt = createdAt.Format(time.RFC3339Nano)
			binding.ExpiresAt = createdAt.Add(5 * time.Minute).Format(time.RFC3339Nano)
			calls := 0
			createScopedUploadToken = func(_ string, _ string, _ string, _ string, _ []datastore.BuildArg, expiry time.Time, got datastore.UploadAuthorityBinding, gotJobID string) error {
				calls++
				if gotJobID != durableJobID {
					t.Errorf("stored durable job id = %q, want %q", gotJobID, durableJobID)
				}
				if expiry.Format(time.RFC3339Nano) != binding.ExpiresAt || got != binding {
					t.Errorf("storage changed binding or expiry: expiry=%s want=%s", expiry, binding.ExpiresAt)
				}
				return nil
			}
			payload, err := commons.JsonB64Encode(CreateCLIDeployTokenRequest{
				OSID: "app-" + binding.AppID, CliUploadID: binding.UploadID, Purpose: tc.purpose,
				ExpirySeconds: tc.expirySeconds, AuthorizationClassification: datastore.AuthorizationScoped,
				AuthorizationBinding: &binding, DurableJobID: durableJobID,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, response, err := CreateCLIDeployToken(payload)
			if err != nil {
				t.Fatal(err)
			}
			var decoded CreateCLIDeployTokenResponse
			if err := commons.JsonB64Decode(response, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Success != tc.wantSuccess || (calls == 1) != tc.wantSuccess {
				t.Fatalf("success=%v calls=%d wantSuccess=%v message=%q", decoded.Success, calls, tc.wantSuccess, decoded.Message)
			}
			if tc.wantSuccess && decoded.ExpiresAt != binding.ExpiresAt {
				t.Fatalf("response expiry=%s want=%s", decoded.ExpiresAt, binding.ExpiresAt)
			}
		})
	}
}

// A scoped request without its durable job id gets the reason, not the general
// "Failed to store token" (FCR 2642).
func TestCreateCLIDeployToken_NamesAMissingDurableJobID(t *testing.T) {
	original := createScopedUploadToken
	t.Cleanup(func() { createScopedUploadToken = original })
	createScopedUploadToken = func(string, string, string, string, []datastore.BuildArg, time.Time, datastore.UploadAuthorityBinding, string) error {
		t.Error("a request without a durable job id reached the store")
		return errors.New("invalid durable job id")
	}
	binding := instructionBinding()
	payload, err := commons.JsonB64Encode(CreateCLIDeployTokenRequest{
		OSID:                        "app-" + binding.AppID,
		CliUploadID:                 binding.UploadID,
		ExpirySeconds:               300,
		AuthorizationClassification: datastore.AuthorizationScoped,
		AuthorizationBinding:        &binding,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, response, err := CreateCLIDeployToken(payload)
	if err != nil {
		t.Fatal(err)
	}
	var decoded CreateCLIDeployTokenResponse
	if err := commons.JsonB64Decode(response, &decoded); err != nil {
		t.Fatal(err)
	}
	if want := "scoped authorization requires durableJobId"; decoded.Success || decoded.Message != want {
		t.Fatalf("success = %v, message = %q, want the refusal %q", decoded.Success, decoded.Message, want)
	}
}
