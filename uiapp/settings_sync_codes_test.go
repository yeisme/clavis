package uiapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

func TestNormalizeSyncCodeStripsSeparatorsAndCase(t *testing.T) {
	cases := map[string]string{
		"abcd-efgh":                  "ABCDEFGH",
		"  ab cd\tef\ngh  ":          "ABCDEFGH",
		"ABCD_EFGH":                  "ABCDEFGH",
		"abcd\u2010efgh":             "ABCDEFGH", // hyphen
		"abcd\u2013efgh":             "ABCDEFGH", // en dash
		"ab\u200bcd\ufeffef\u00a0gh": "ABCDEFGH", // zero-width space, BOM, NBSP
		"":                           "",
	}
	for in, want := range cases {
		if got := normalizeSyncCode(in); got != want {
			t.Errorf("normalizeSyncCode(%q) = %q, want %q", in, got, want)
		}
	}
	// Characters that are not separators must survive so validation can reject them.
	if got := normalizeSyncCode("ab!c"); got != "AB!C" {
		t.Errorf("normalizeSyncCode must keep unexpected characters, got %q", got)
	}
}

func TestValidateSyncCodes(t *testing.T) {
	good := strings.Repeat("ABCD", 8) // 32 chars, A-Z
	cases := []struct {
		name  string
		input string
		check func(string) syncInputIssue
		want  syncInputIssue
	}{
		{"recovery ok", good, validateSyncRecoveryCode, syncInputOK},
		{"recovery grouped", formatSyncCodeGroups(good, 4), validateSyncRecoveryCode, syncInputOK},
		{"recovery lower", strings.ToLower(good), validateSyncRecoveryCode, syncInputOK},
		{"recovery digits 2-7", strings.Repeat("2345", 8), validateSyncRecoveryCode, syncInputOK},
		{"recovery empty", "  - ", validateSyncRecoveryCode, syncInputEmpty},
		{"recovery short", good[:31], validateSyncRecoveryCode, syncInputTooShort},
		{"recovery long", good + "A", validateSyncRecoveryCode, syncInputTooLong},
		{"recovery digit 1 is not base32", strings.Repeat("ABC1", 8), validateSyncRecoveryCode, syncInputBadChars},
		{"recovery digit 0", strings.Repeat("ABC0", 8), validateSyncRecoveryCode, syncInputBadChars},
		{"recovery digit 8", strings.Repeat("ABC8", 8), validateSyncRecoveryCode, syncInputBadChars},
		{"recovery punctuation beats length", "ABC!", validateSyncRecoveryCode, syncInputBadChars},
		{"short ok", "abcd-efgh", validateSyncShortCode, syncInputOK},
		{"short short", "abcd", validateSyncShortCode, syncInputTooShort},
		{"short bad", "abcd-ef1h", validateSyncShortCode, syncInputBadChars},
	}
	for _, tc := range cases {
		if got := tc.check(tc.input); got != tc.want {
			t.Errorf("%s: issue = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestSyncRecoveryCodesMatch(t *testing.T) {
	code := strings.Repeat("ABCD", 8)
	if !syncRecoveryCodesMatch(code, formatSyncCodeGroups(code, 4)) {
		t.Error("grouped code must match the ungrouped original")
	}
	if !syncRecoveryCodesMatch(code, strings.ToLower(code)) {
		t.Error("case must not matter")
	}
	if syncRecoveryCodesMatch(code, strings.Repeat("ABCD", 7)+"ABCE") {
		t.Error("one wrong character must not match")
	}
	if syncRecoveryCodesMatch(code, code[:31]) {
		t.Error("a prefix must not match")
	}
	if syncRecoveryCodesMatch("", "") || syncRecoveryCodesMatch("", "ABCD") {
		t.Error("an empty (cleared) secret must never match anything, including an empty field")
	}
}

func TestFormatSyncCodeGroups(t *testing.T) {
	if got := formatSyncCodeGroups("abcdefghijklmnop", 4); got != "ABCD-EFGH-IJKL-MNOP" {
		t.Errorf("groups = %q", got)
	}
	if got := formatSyncCodeGroups("abcdefghi", 4); got != "ABCD-EFGH-I" {
		t.Errorf("ragged tail = %q", got)
	}
	if got := formatSyncCodeGroups("abc", 4); got != "ABC" {
		t.Errorf("short code = %q", got)
	}
	if got := formatSyncCodeGroups("abcd-efgh", 4); got != "ABCD-EFGH" {
		t.Errorf("already grouped input must not double the separators, got %q", got)
	}
}

func TestSyncFingerprintHelpers(t *testing.T) {
	const fp = "a1b2c3d4e5f60789"
	if got := formatSyncFingerprint(fp); got != "a1b2 c3d4 e5f6 0789" {
		t.Errorf("formatSyncFingerprint = %q", got)
	}
	for _, typed := range []string{fp, "A1B2 C3D4 E5F6 0789", "a1:b2:c3:d4:e5:f6:07:89", "a1b2-c3d4-e5f6-0789"} {
		if validateSyncFingerprint(typed) != syncInputOK {
			t.Errorf("fingerprint %q must validate", typed)
		}
		if !syncFingerprintsMatch(fp, typed) {
			t.Errorf("fingerprint %q must match %q", typed, fp)
		}
	}
	if syncFingerprintsMatch(fp, "a1b2c3d4e5f60788") || syncFingerprintsMatch("", "") {
		t.Error("different or empty fingerprints must not match")
	}
	if got := validateSyncFingerprint("a1b2"); got != syncInputTooShort {
		t.Errorf("short fingerprint issue = %d", got)
	}
	if got := validateSyncFingerprint(fp + "00"); got != syncInputTooLong {
		t.Errorf("long fingerprint issue = %d", got)
	}
	if got := validateSyncFingerprint("zzzzzzzzzzzzzzzz"); got != syncInputBadChars {
		t.Errorf("non-hex fingerprint issue = %d", got)
	}
}

func TestValidateAndSuggestSyncName(t *testing.T) {
	valid := []string{"clavis", "Alice-MacBook.local", "a_b-c@d", "x", strings.Repeat("a", 64)}
	for _, n := range valid {
		if validateSyncName(n) != syncInputOK {
			t.Errorf("%q must be valid", n)
		}
	}
	invalid := map[string]syncInputIssue{
		"":                      syncInputEmpty,
		".hidden":               syncInputBadChars,
		"a..b":                  syncInputBadChars,
		"a/b":                   syncInputBadChars,
		`a\b`:                   syncInputBadChars,
		"has space":             syncInputBadChars,
		"名字":                    syncInputBadChars,
		strings.Repeat("a", 65): syncInputTooLong,
	}
	for n, want := range invalid {
		if got := validateSyncName(n); got != want {
			t.Errorf("validateSyncName(%q) = %d, want %d", n, got, want)
		}
	}

	suggestions := map[string]string{
		"Alice's MacBook Pro.local": "Alice-s-MacBook-Pro.local",
		"  mini  ":                  "mini",
		"..weird..name..":           "weird.name",
		"名字":                        "device",
		"":                          "device",
		"---":                       "device",
	}
	for in, want := range suggestions {
		got := suggestSyncName(in)
		if got != want {
			t.Errorf("suggestSyncName(%q) = %q, want %q", in, got, want)
		}
		if validateSyncName(got) != syncInputOK {
			t.Errorf("suggestSyncName(%q) = %q is not itself valid", in, got)
		}
	}
	if got := suggestSyncName(strings.Repeat("a", 200)); len(got) > syncNameMaxLen || validateSyncName(got) != syncInputOK {
		t.Errorf("suggestSyncName must cap length, got %d chars", len(got))
	}
}

func TestValidateSyncDirInput(t *testing.T) {
	ok := []string{"/Volumes/Cloud/Clavis Sync", "~", "~/Dropbox/Clavis", `~\Dropbox`, "  /tmp/x  "}
	for _, p := range ok {
		if validateSyncDirInput(p) != syncInputOK {
			t.Errorf("%q must be accepted", p)
		}
	}
	bad := map[string]syncInputIssue{
		"":                              syncInputEmpty,
		"   ":                           syncInputEmpty,
		"Dropbox/Clavis":                syncInputRelative,
		"./here":                        syncInputRelative,
		"/tmp/a\x00b":                   syncInputBadChars,
		"/tmp/a\nb":                     syncInputBadChars,
		"/" + strings.Repeat("a", 1100): syncInputTooLong,
	}
	for p, want := range bad {
		if got := validateSyncDirInput(p); got != want {
			t.Errorf("validateSyncDirInput(%q) = %d, want %d", p, got, want)
		}
	}
}

func TestAbbreviateSyncPath(t *testing.T) {
	const home = "/home/tester"
	cases := map[string]string{
		"/home/tester":                "~",
		"/home/tester/Dropbox/Clavis": "~/Dropbox/Clavis",
		"/home/testerX/Dropbox":       "/home/testerX/Dropbox", // not a child of home
		"/mnt/cloud":                  "/mnt/cloud",
		"":                            "",
	}
	for in, want := range cases {
		if got := abbreviateSyncPath(in, home); got != want {
			t.Errorf("abbreviateSyncPath(%q) = %q, want %q", in, got, want)
		}
	}
	if got := abbreviateSyncPath("/home/tester/x", ""); got != "/home/tester/x" {
		t.Errorf("without a home dir the path must be unchanged, got %q", got)
	}
}

func TestSyncCountdown(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	expires := now.Add(120 * time.Second)
	if got := syncOfferRemaining(expires, now); got != 120*time.Second {
		t.Errorf("remaining = %v", got)
	}
	if got := syncOfferRemaining(expires, now.Add(121*time.Second)); got != 0 {
		t.Errorf("expired offer must report 0, got %v", got)
	}
	if got := syncOfferRemaining(time.Time{}, now); got != 0 {
		t.Errorf("zero expiry must report 0, got %v", got)
	}
	cases := map[time.Duration]string{
		120 * time.Second:             "2:00",
		119*time.Second + 1:           "2:00", // rounds up: never shows 0:00 while valid
		61 * time.Second:              "1:01",
		time.Second:                   "0:01",
		time.Millisecond:              "0:01",
		0:                             "0:00",
		-5 * time.Second:              "0:00",
		9*time.Minute + 5*time.Second: "9:05",
	}
	for d, want := range cases {
		if got := formatSyncCountdown(d); got != want {
			t.Errorf("formatSyncCountdown(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestClassifySyncError(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{coresync.ErrPairingCodeExpired, "settings.sync.err.code_expired"},
		{fmt.Errorf("wrapped: %w", coresync.ErrPairingFingerprint), "settings.sync.err.fingerprint_mismatch"},
		{coresync.ErrPairingTicket, "settings.sync.err.ticket_invalid"},
		{coresync.ErrPairingCodeUsed, "settings.sync.err.code_used"},
		{coresync.ErrStoreDeviceRevoked, "settings.sync.err.device_revoked"},
		{coresync.ErrStoreDeviceMissing, "settings.sync.err.device_not_paired"},
		{coresync.ErrStoreAccountExists, "settings.sync.err.account_exists"},
		{coresync.ErrConflictNotFound, "settings.sync.err.conflict_gone"},
		{coresync.ErrClassForbidden, "settings.sync.err.class_forbidden"},
		{fmt.Errorf("%w: media", coresync.ErrClassNotAllowed), "settings.sync.err.class_not_allowed"},
		{ErrSyncJoinCodeInvalid, "settings.sync.err.join_code_invalid"},
		{ErrSyncAccountMismatch, "settings.sync.err.account_mismatch"},
		{ErrSyncRecoveryMismatch, "settings.sync.err.recovery_mismatch"},
		{ErrSyncNotConfigured, "settings.sync.err.not_configured"},
		{ErrSyncUnsupported, "settings.sync.err.unsupported"},
		{ErrSyncDirInvalid, "settings.sync.err.dir_invalid"},
		{context.DeadlineExceeded, "settings.sync.err.timeout"},
		{fmt.Errorf("sync: %w", context.Canceled), "settings.sync.err.canceled"},
		// pkg/core/sync reports a wrong recovery code as a plain string.
		{errors.New("sync: recovery code does not match"), "settings.sync.err.recovery_mismatch"},
		{errors.New("sync: recovery code must be saved and confirmed before sync is enabled"), "settings.sync.err.recovery_unconfirmed"},
		{errors.New("something nobody anticipated"), "settings.sync.err.generic"},
	}
	for _, tc := range cases {
		got := classifySyncError(tc.err, "/home/tester")
		if got.Key != tc.want {
			t.Errorf("classifySyncError(%v) = %q, want %q", tc.err, got.Key, tc.want)
		}
		if got.Key != "settings.sync.err.generic" && got.Detail != "" {
			t.Errorf("classified error %v must not leak a raw detail, got %q", tc.err, got.Detail)
		}
	}
	if classifySyncError(nil, "").Key != "" {
		t.Error("nil error must classify to the empty value")
	}
}

func TestSanitizeSyncErrorDetail(t *testing.T) {
	got := sanitizeSyncErrorDetail("open /home/tester/Dropbox/x:\n permission   denied", "/home/tester")
	if got != "open ~/Dropbox/x: permission denied" {
		t.Errorf("home dir / whitespace not normalised: %q", got)
	}
	secret := "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP" // shaped like a recovery code
	got = sanitizeSyncErrorDetail("recovery "+secret+" rejected", "")
	if strings.Contains(got, secret) || !strings.Contains(got, "…") {
		t.Errorf("recovery-code-shaped text must be redacted, got %q", got)
	}
	long := sanitizeSyncErrorDetail(strings.Repeat("word ", 100), "")
	if n := len([]rune(long)); n > syncErrorDetailMx+1 {
		t.Errorf("detail must be capped, got %d runes", n)
	}
	if got := sanitizeSyncErrorDetail("x", "/"); got != "x" {
		t.Errorf("a root home dir must not rewrite every slash, got %q", got)
	}
}

func TestSyncErrorRuleKeysAreRegistered(t *testing.T) {
	for _, rule := range syncErrorRules {
		if !hasBothLanguages(rule.key) {
			t.Errorf("error rule key %q is missing from the i18n tables", rule.key)
		}
	}
	if !hasBothLanguages("settings.sync.err.generic") {
		t.Error("the generic error key must exist")
	}
}

func TestSyncPayloadPreviewPrivacyPolicy(t *testing.T) {
	text := []byte(`{"trigger":";sig","body":"Best regards,\nAlice"}`)

	p := syncPayloadPreview(coresync.Snippets, text)
	if p.Kind != syncPreviewText || p.Size != len(text) || !strings.Contains(p.Text, ";sig") {
		t.Errorf("snippet payload must be excerpted, got %+v", p)
	}
	if strings.ContainsAny(p.Text, "\n\r\t") {
		t.Errorf("preview must be a single line, got %q", p.Text)
	}

	// Classes that carry what a person copied or typed show metadata only.
	for _, class := range []coresync.DataClass{coresync.ClipboardText, coresync.Media, coresync.LearningData, coresync.SensitiveVault, coresync.Passwords, coresync.KeyManager} {
		hidden := syncPayloadPreview(class, text)
		if hidden.Kind != syncPreviewHidden || hidden.Text != "" || hidden.Size != len(text) {
			t.Errorf("class %s must not be previewed, got %+v", class, hidden)
		}
	}

	if got := syncPayloadPreview(coresync.Snippets, nil); got.Kind != syncPreviewEmpty || got.Size != 0 {
		t.Errorf("empty payload = %+v", got)
	}
	if got := syncPayloadPreview(coresync.Snippets, []byte{0xff, 0xfe, 0x00, 0x01, 0x02}); got.Kind != syncPreviewBinary {
		t.Errorf("invalid UTF-8 must be reported as binary, got %+v", got)
	}
	if got := syncPayloadPreview(coresync.Snippets, []byte("\x00\x01\x02\x03\x04\x05\x06\x07 hi")); got.Kind != syncPreviewBinary {
		t.Errorf("control-heavy payload must be reported as binary, got %+v", got)
	}

	long := []byte(strings.Repeat("词", 400)) // multi-byte runes: a byte cut must not look binary
	got := syncPayloadPreview(coresync.Snippets, long)
	if got.Kind != syncPreviewText {
		t.Fatalf("long CJK payload kind = %d, want text (cut mid-rune is not binary)", got.Kind)
	}
	if n := len([]rune(got.Text)); n > syncPreviewRunes+1 {
		t.Errorf("preview must be capped at %d runes, got %d", syncPreviewRunes, n)
	}
}

func TestFormatSyncSize(t *testing.T) {
	cases := map[int]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1536: "1.5 KB", 1024 * 1024: "1.0 MB"}
	for n, want := range cases {
		if got := formatSyncSize(n); got != want {
			t.Errorf("formatSyncSize(%d) = %q, want %q", n, got, want)
		}
	}
}
