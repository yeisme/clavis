package uiapp

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

// This file holds the pure, I/O-free helpers behind the Sync settings page:
// normalising and validating the codes a person reads off one screen and types
// into another, classifying backend errors into UI messages, and deciding how
// much of a conflicting payload may be previewed. Nothing here touches the
// network, the disk or the keystore, so every rule is unit-testable.

const (
	// syncRecoveryCodeLen is the length of a recovery code: 20 random bytes in
	// unpadded RFC 4648 base32 (pkg/core/sync Client.PrepareRecoveryCode).
	syncRecoveryCodeLen = 32
	// syncShortCodeLen is the length of a pairing short code (PairingBundle).
	syncShortCodeLen = 8
	// syncFingerprintLen is the number of hex digits in a device fingerprint
	// (coresync.PairingFingerprint: hex of the first 8 bytes of a SHA-256).
	syncFingerprintLen = 16

	syncNameMaxLen    = 64
	syncPathMaxLen    = 1024
	syncJoinCodeMax   = 4096
	syncPayloadMax    = 16384
	syncPreviewRunes  = 96
	syncPreviewBytes  = 512
	syncErrorDetailMx = 160
)

// syncInputIssue says why a typed value was rejected. The zero value is
// "accepted", so a missing check can never pass silently as an error.
type syncInputIssue uint8

const (
	syncInputOK syncInputIssue = iota
	syncInputEmpty
	syncInputTooShort
	syncInputTooLong
	syncInputBadChars
	syncInputRelative
)

// normalizeSyncCode strips everything a person or a chat app may add around a
// code (spaces, hyphens, underscores, typographic dashes, zero-width format
// characters) and upper-cases it, so "abcd-efgh ijkl" compares equal to
// "ABCDEFGHIJKL". It deliberately does NOT drop other characters: an
// unexpected one must surface as a validation error, not vanish.
func normalizeSyncCode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case unicode.IsSpace(r), unicode.Is(unicode.Cf, r):
			continue
		case r == '-', r == '_', r == '‐', r == '‑', r == '‒', r == '–', r == '—', r == '−':
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}

// validateSyncBase32Code checks an already-normalised RFC 4648 base32 code
// (alphabet A-Z and 2-7) against its fixed length. A bad character is reported
// before a bad length because it is the more actionable message.
func validateSyncBase32Code(normalized string, wantLen int) syncInputIssue {
	if normalized == "" {
		return syncInputEmpty
	}
	for _, r := range normalized {
		if (r < 'A' || r > 'Z') && (r < '2' || r > '7') {
			return syncInputBadChars
		}
	}
	switch n := utf8.RuneCountInString(normalized); {
	case n < wantLen:
		return syncInputTooShort
	case n > wantLen:
		return syncInputTooLong
	}
	return syncInputOK
}

func validateSyncRecoveryCode(typed string) syncInputIssue {
	return validateSyncBase32Code(normalizeSyncCode(typed), syncRecoveryCodeLen)
}

func validateSyncShortCode(typed string) syncInputIssue {
	return validateSyncBase32Code(normalizeSyncCode(typed), syncShortCodeLen)
}

// syncRecoveryCodesMatch reports whether typed is the same recovery code as
// expected, ignoring separators and case. It is false whenever expected is
// empty, so a cleared secret can never "match" an empty text field.
func syncRecoveryCodesMatch(expected, typed string) bool {
	e, t := normalizeSyncCode(expected), normalizeSyncCode(typed)
	if e == "" || len(e) != len(t) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(e), []byte(t)) == 1
}

// formatSyncCodeGroups renders a code in groups separated by hyphens
// ("ABCD-EFGH-…") so it is easy to read aloud and copy by hand.
func formatSyncCodeGroups(code string, group int) string {
	runes := []rune(normalizeSyncCode(code))
	if group <= 0 || len(runes) <= group {
		return string(runes)
	}
	var b strings.Builder
	for i := 0; i < len(runes); i += group {
		if i > 0 {
			b.WriteByte('-')
		}
		b.WriteString(string(runes[i:min(i+group, len(runes))]))
	}
	return b.String()
}

// normalizeSyncFingerprint lower-cases a typed fingerprint and drops the
// separators people put between hex groups.
func normalizeSyncFingerprint(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case unicode.IsSpace(r), unicode.Is(unicode.Cf, r), r == ':', r == '-', r == '_':
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func validateSyncFingerprint(typed string) syncInputIssue {
	n := normalizeSyncFingerprint(typed)
	if n == "" {
		return syncInputEmpty
	}
	for _, r := range n {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return syncInputBadChars
		}
	}
	switch {
	case len(n) < syncFingerprintLen:
		return syncInputTooShort
	case len(n) > syncFingerprintLen:
		return syncInputTooLong
	}
	return syncInputOK
}

// formatSyncFingerprint groups a fingerprint in fours ("a1b2 c3d4 …") for
// side-by-side comparison between two screens.
func formatSyncFingerprint(fp string) string {
	runes := []rune(normalizeSyncFingerprint(fp))
	if len(runes) <= 4 {
		return string(runes)
	}
	var b strings.Builder
	for i := 0; i < len(runes); i += 4 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(string(runes[i:min(i+4, len(runes))]))
	}
	return b.String()
}

// syncFingerprintsMatch compares two fingerprints ignoring case and grouping.
func syncFingerprintsMatch(a, b string) bool {
	na, nb := normalizeSyncFingerprint(a), normalizeSyncFingerprint(b)
	return na != "" && subtle.ConstantTimeCompare([]byte(na), []byte(nb)) == 1
}

// validateSyncName mirrors the backend's path-segment rule for account and
// device identifiers (internal/sync safePathSegment) so a bad name is caught
// on the field instead of surfacing as a transport error after Next.
func validateSyncName(s string) syncInputIssue {
	switch {
	case s == "":
		return syncInputEmpty
	case utf8.RuneCountInString(s) > syncNameMaxLen:
		return syncInputTooLong
	case strings.HasPrefix(s, ".") || strings.Contains(s, ".."):
		return syncInputBadChars
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-' || r == '@'
		if !ok {
			return syncInputBadChars
		}
	}
	return syncInputOK
}

// suggestSyncName turns a host name ("Alice's MacBook Pro.local") into a valid
// device or account identifier ("Alice-s-MacBook-Pro.local"). It never returns
// an empty or invalid name.
func suggestSyncName(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.TrimSpace(raw) {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '@'
		switch {
		case ok:
			b.WriteRune(r)
			lastDash = false
		case !lastDash:
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := b.String()
	for strings.Contains(out, "..") {
		out = strings.ReplaceAll(out, "..", ".")
	}
	out = strings.Trim(out, ".-_@")
	if len(out) > syncNameMaxLen {
		out = strings.Trim(out[:syncNameMaxLen], ".-_@")
	}
	if validateSyncName(out) != syncInputOK {
		return "device"
	}
	return out
}

// validateSyncDirInput accepts an absolute path or a "~"-relative one (the host
// expands it). Existence, writability and symlink checks belong to the backend,
// which owns the directory; this only rejects input that cannot possibly work.
func validateSyncDirInput(p string) syncInputIssue {
	p = strings.TrimSpace(p)
	switch {
	case p == "":
		return syncInputEmpty
	case utf8.RuneCountInString(p) > syncPathMaxLen:
		return syncInputTooLong
	case strings.ContainsAny(p, "\x00\r\n"):
		return syncInputBadChars
	case p == "~", strings.HasPrefix(p, "~/"), strings.HasPrefix(p, `~\`), filepath.IsAbs(p):
		return syncInputOK
	}
	return syncInputRelative
}

// abbreviateSyncPath shows a path under the user's home directory as "~/…" so
// screens and screenshots never carry the local account name.
func abbreviateSyncPath(p, home string) string {
	if strings.TrimSpace(home) == "" || strings.TrimSpace(p) == "" {
		return p
	}
	clean, h := filepath.Clean(p), filepath.Clean(home)
	if clean == h {
		return "~"
	}
	if strings.HasPrefix(clean, h+string(filepath.Separator)) {
		return "~" + clean[len(h):]
	}
	return p
}

// syncOfferRemaining is how long a pairing offer stays valid at now.
func syncOfferRemaining(expiresAt, now time.Time) time.Duration {
	if expiresAt.IsZero() {
		return 0
	}
	if d := expiresAt.Sub(now); d > 0 {
		return d
	}
	return 0
}

// formatSyncCountdown renders a remaining duration as m:ss, rounding up so the
// display never shows 0:00 while the offer is still valid.
func formatSyncCountdown(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int(math.Ceil(d.Seconds()))
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}

// syncEffectiveSnapshot corrects the status reader's idea of "signed in".
//
// The desktop status reader reports LoggedIn for any install that has a state
// database, a confirmed recovery flag or merely an existing default shared folder,
// and then invents the account "local-dir". Such an install has no device in any
// account: its DeviceID is empty, because the device id is persisted together with
// the account id once a device has genuinely set up or joined. Treating it as signed
// in hid the set-up screen and offered cards that could only answer "not set up".
func syncEffectiveSnapshot(s coresync.StatusSnapshot) coresync.StatusSnapshot {
	if s.LoggedIn && strings.TrimSpace(s.DeviceID) == "" {
		s.LoggedIn = false
	}
	return s
}

// ---------------------------------------------------------------------------
// Backend error vocabulary
// ---------------------------------------------------------------------------

// The host adapter returns these (wrapped is fine) for conditions the UI has a
// dedicated message for. Backend sentinels from pkg/core/sync are recognised
// directly, so the adapter only needs these for what the core cannot express.
var (
	ErrSyncJoinCodeInvalid  = errors.New("sync ui: join code is not valid")
	ErrSyncPayloadInvalid   = errors.New("sync ui: pairing payload is not valid")
	ErrSyncAccountMismatch  = errors.New("sync ui: join code belongs to another account")
	ErrSyncNotConfigured    = errors.New("sync ui: sync is not set up on this device")
	ErrSyncRecoveryMismatch = errors.New("sync ui: recovery code does not match")
	ErrSyncUnsupported      = errors.New("sync ui: operation is not supported by this build")
	ErrSyncDirInvalid       = errors.New("sync ui: shared folder is not usable")
	// ErrSyncAlreadyConfigured: this device already set sync up or joined an account.
	ErrSyncAlreadyConfigured = errors.New("sync ui: sync is already set up on this device")
	// ErrSyncFolderInUse: the folder already holds a sync account, so a new one cannot
	// be set up in it.
	ErrSyncFolderInUse = errors.New("sync ui: the shared folder already holds a sync account")
)

// syncErrorInfo is a backend error reduced to what may be shown: an i18n key
// for the headline and, only for unclassified errors, a sanitised one-line
// detail. Raw error text is never rendered as-is.
type syncErrorInfo struct {
	Key    string
	Detail string
}

type syncErrorRule struct {
	target error
	key    string
}

// syncErrorRules is ordered: the first match wins, so specific sentinels come
// before broad ones.
var syncErrorRules = []syncErrorRule{
	{context.DeadlineExceeded, "settings.sync.err.timeout"},
	{context.Canceled, "settings.sync.err.canceled"},
	{coresync.ErrPairingCodeExpired, "settings.sync.err.code_expired"},
	{coresync.ErrPairingCodeUsed, "settings.sync.err.code_used"},
	{coresync.ErrPairingFingerprint, "settings.sync.err.fingerprint_mismatch"},
	{coresync.ErrPairingTicket, "settings.sync.err.ticket_invalid"},
	{coresync.ErrStoreDeviceRevoked, "settings.sync.err.device_revoked"},
	{coresync.ErrStoreDeviceMissing, "settings.sync.err.device_not_paired"},
	{coresync.ErrStoreAccountExists, "settings.sync.err.account_exists"},
	{coresync.ErrStoreAccountMissing, "settings.sync.err.account_missing"},
	{coresync.ErrConflictNotFound, "settings.sync.err.conflict_gone"},
	{coresync.ErrClassForbidden, "settings.sync.err.class_forbidden"},
	{coresync.ErrClassNotAllowed, "settings.sync.err.class_not_allowed"},
	{ErrSyncJoinCodeInvalid, "settings.sync.err.join_code_invalid"},
	{ErrSyncPayloadInvalid, "settings.sync.err.payload_invalid"},
	{ErrSyncAccountMismatch, "settings.sync.err.account_mismatch"},
	{ErrSyncNotConfigured, "settings.sync.err.not_configured"},
	{ErrSyncRecoveryMismatch, "settings.sync.err.recovery_mismatch"},
	{ErrSyncUnsupported, "settings.sync.err.unsupported"},
	{ErrSyncDirInvalid, "settings.sync.err.dir_invalid"},
	{ErrSyncAlreadyConfigured, "settings.sync.err.already_configured"},
	{ErrSyncFolderInUse, "settings.sync.err.folder_in_use"},
	{coresync.ErrStoreInvalidArgument, "settings.sync.err.invalid_argument"},
}

// syncSecretLike matches long base32 runs (recovery codes are 32 characters) so
// they can never ride along inside an error detail.
var syncSecretLike = regexp.MustCompile(`[A-Za-z2-7]{26,}`)

// classifySyncError maps err to its UI message. home, when non-empty, is
// replaced by "~" in any detail so the local account name is not displayed.
func classifySyncError(err error, home string) syncErrorInfo {
	if err == nil {
		return syncErrorInfo{}
	}
	for _, rule := range syncErrorRules {
		if errors.Is(err, rule.target) {
			return syncErrorInfo{Key: rule.key}
		}
	}
	// pkg/core/sync reports recovery-code problems as plain errors; recognise
	// their text until the core exports sentinels for them.
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "recovery code does not match") {
		return syncErrorInfo{Key: "settings.sync.err.recovery_mismatch"}
	}
	// The same applies to "recovery code must be saved and confirmed": a device
	// that joined without confirming the code can pull but cannot upload, and
	// "keep this device's version" is an upload.
	if strings.Contains(lower, "recovery code must be saved and confirmed") {
		return syncErrorInfo{Key: "settings.sync.err.recovery_unconfirmed"}
	}
	return syncErrorInfo{Key: "settings.sync.err.generic", Detail: sanitizeSyncErrorDetail(err.Error(), home)}
}

// sanitizeSyncErrorDetail collapses an error message to one short line, hides
// the home directory and anything shaped like a recovery code.
func sanitizeSyncErrorDetail(msg, home string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	if h := strings.TrimSpace(home); h != "" && h != "/" {
		msg = strings.ReplaceAll(msg, h, "~")
	}
	msg = syncSecretLike.ReplaceAllString(msg, "…")
	if utf8.RuneCountInString(msg) > syncErrorDetailMx {
		msg = string([]rune(msg)[:syncErrorDetailMx]) + "…"
	}
	return msg
}

// ---------------------------------------------------------------------------
// Conflict payload previews
// ---------------------------------------------------------------------------

type syncPreviewKind uint8

const (
	syncPreviewEmpty  syncPreviewKind = iota // zero-length payload
	syncPreviewText                          // Text holds a short single-line excerpt
	syncPreviewBinary                        // not human-readable text
	syncPreviewHidden                        // class is not previewable (privacy)
)

// syncPreview is everything the conflict list may show about one side of a
// conflict. The payload bytes themselves are dropped as soon as it is built.
type syncPreview struct {
	Kind syncPreviewKind
	Text string
	Size int
}

// syncPreviewable lists the data classes whose payloads may be excerpted in the
// conflict list. Clipboard text, media, learning data and the sensitive vault
// show metadata only: an excerpt of what a person copied or typed has no place
// on a settings screen.
func syncPreviewable(class coresync.DataClass) bool {
	switch class {
	case coresync.InputMethod, coresync.ApplicationCtx, coresync.Templates,
		coresync.Snippets, coresync.Glossary, coresync.ConfigBaseline:
		return true
	}
	return false
}

// syncPayloadPreview builds the safe description of a payload for the conflict
// list: its size always, a one-line excerpt only for previewable classes.
func syncPayloadPreview(class coresync.DataClass, payload []byte) syncPreview {
	size := len(payload)
	if size == 0 {
		return syncPreview{Kind: syncPreviewEmpty}
	}
	if !syncPreviewable(class) {
		return syncPreview{Kind: syncPreviewHidden, Size: size}
	}
	head := payload[:min(size, syncPreviewBytes)]
	// A cut in the middle of a multi-byte rune is not binary data.
	for trim := 0; trim < utf8.UTFMax && len(head) > 0 && !utf8.Valid(head); trim++ {
		head = head[:len(head)-1]
	}
	if !utf8.Valid(head) {
		return syncPreview{Kind: syncPreviewBinary, Size: size}
	}
	text := string(head)
	control, total := 0, 0
	for _, r := range text {
		total++
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			control++
		}
	}
	if total > 0 && control*20 > total {
		return syncPreview{Kind: syncPreviewBinary, Size: size}
	}
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > syncPreviewRunes {
		text = string(runes[:syncPreviewRunes]) + "…"
	} else if size > len(head) {
		text += "…"
	}
	return syncPreview{Kind: syncPreviewText, Text: text, Size: size}
}

// formatSyncSize renders a byte count compactly for the conflict list.
func formatSyncSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}
