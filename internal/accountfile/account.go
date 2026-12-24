// Package accountfile owns the OpenDesign CPA auth-file format: claiming,
// parsing, building host auth data, and the sign-in field update.
package accountfile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	ProviderType       = "opendesign"
	OAuthProvider      = ProviderType
	LegacyProviderType = "openai-compatible-opendesign"

	authFileSuffix = ".json"
	maxKeyLength   = 4096
	authKindAPIKey = "apikey"
)

const (
	fieldType          = "type"
	fieldOAuthProvider = "oauth_provider"
	fieldAPIKey        = "api_key"
	fieldControlKey    = "control_key"
	fieldControlKeyID  = "control_key_id"
	fieldUserID        = "user_id"
	fieldEmail         = "email"
	fieldUserName      = "user_name"
	fieldAPIURL        = "api_url"
	fieldWorkspaceID   = "workspace_id"
	fieldWorkspaceName = "workspace_name"
	fieldLoggedInAt    = "logged_in_at"
	fieldModelRevision = "model_revision"
	fieldLabel         = "label"
	fieldPrefix        = "prefix"
	fieldProxyURL      = "proxy_url"
	fieldWeight        = "weight"
	fieldPriority      = "priority"
	fieldNote          = "note"
	fieldDisabled      = "disabled"
)

var (
	// ErrInvalidJSON marks malformed auth-file JSON.
	ErrInvalidJSON = errors.New("invalid auth-file JSON")
	// ErrNotOpenDesign marks a valid JSON object owned by another provider.
	ErrNotOpenDesign = errors.New("not an OpenDesign credential")
)

// hostFields are the fields CPA reads from auth metadata. Everything else,
// including the keys, stays in the stored file.
var hostFields = []string{
	fieldLabel, fieldPrefix, fieldProxyURL, fieldWeight, fieldPriority, fieldNote, fieldDisabled,
	fieldEmail, fieldModelRevision,
}

// Record is one parsed OpenDesign auth file. Unknown fields are preserved
// verbatim in Raw and in updates.
type Record struct {
	fileName string
	fields   map[string]json.RawMessage
	raw      []byte
}

// SignIn is the field set written when an OpenDesign user signs in.
type SignIn struct {
	APIKey        string
	ControlKey    string
	ControlKeyID  string
	UserID        string
	Email         string
	UserName      string
	APIURL        string
	WorkspaceID   string
	WorkspaceName string
	LoggedInAt    string
}

func decodeObject(raw []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	if fields == nil {
		return nil, fmt.Errorf("%w: object required", ErrInvalidJSON)
	}
	return fields, nil
}

func rawString(fields map[string]json.RawMessage, key string) string {
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

func rawBool(fields map[string]json.RawMessage, key string) bool {
	raw, ok := fields[key]
	if !ok {
		return false
	}
	var value bool
	return json.Unmarshal(raw, &value) == nil && value
}

func rawOurs(fields map[string]json.RawMessage) bool {
	kind := strings.ToLower(strings.TrimSpace(rawString(fields, fieldType)))
	if kind == ProviderType || kind == LegacyProviderType {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(rawString(fields, fieldOAuthProvider)), OAuthProvider)
}

// IsOpenDesign reports whether raw JSON is an OpenDesign auth record.
func IsOpenDesign(raw []byte) bool {
	fields, err := decodeObject(raw)
	return err == nil && rawOurs(fields)
}

// IsSafeKey accepts a bounded printable ASCII token that can be placed in an
// Authorization header without whitespace or control characters.
func IsSafeKey(raw string) bool {
	if raw == "" || len(raw) > maxKeyLength {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] >= 0x7f {
			return false
		}
	}
	return true
}

func apiKeyFrom(fields map[string]json.RawMessage) (string, error) {
	key := rawString(fields, fieldAPIKey)
	if !IsSafeKey(key) {
		return "", errors.New("opendesign auth record has an invalid api key")
	}
	return key, nil
}

// Parse validates and parses an OpenDesign auth record. fileName is the host
// file name; when empty the embedded id is used.
func Parse(fileName string, raw []byte) (Record, error) {
	fields, err := decodeObject(raw)
	if err != nil {
		return Record{}, err
	}
	if !rawOurs(fields) {
		return Record{}, ErrNotOpenDesign
	}
	if _, err := apiKeyFrom(fields); err != nil {
		return Record{}, err
	}
	// CPA expands header values starting with $ from the caller's request.
	if id := rawString(fields, fieldWorkspaceID); id != "" && (!IsSafeKey(id) || strings.HasPrefix(id, "$")) {
		return Record{}, errors.New("invalid OpenDesign workspace id")
	}
	name := strings.TrimSpace(fileName)
	if name == "" {
		name = strings.TrimSpace(rawString(fields, "id"))
	}
	if name == "" {
		return Record{}, errors.New("opendesign auth record has no stable id")
	}
	return Record{fileName: name, fields: fields, raw: append([]byte(nil), raw...)}, nil
}

// New returns an empty named record ready for ApplySignIn.
func New(fileName string) Record {
	return Record{fileName: strings.TrimSpace(fileName), fields: map[string]json.RawMessage{}}
}

// FileName returns the host-visible auth file name.
func (r Record) FileName() string { return r.fileName }

// Raw returns the encoded auth file payload.
func (r Record) Raw() []byte { return append([]byte(nil), r.raw...) }

// APIKey returns the model gateway runtime key.
func (r Record) APIKey() string { return rawString(r.fields, fieldAPIKey) }

// ControlKey returns the account API key, or an empty string when not signed in.
func (r Record) ControlKey() string {
	key := rawString(r.fields, fieldControlKey)
	if !IsSafeKey(key) {
		return ""
	}
	return key
}

// ControlKeyID returns the account API control-key id.
func (r Record) ControlKeyID() string { return rawString(r.fields, fieldControlKeyID) }

// UserID returns the OpenDesign user id.
func (r Record) UserID() string { return strings.TrimSpace(rawString(r.fields, fieldUserID)) }

// AccountAPIURL returns the stored account API URL, if any.
func (r Record) AccountAPIURL() string { return strings.TrimSpace(rawString(r.fields, fieldAPIURL)) }

// WorkspaceID returns the stored workspace id.
func (r Record) WorkspaceID() string { return strings.TrimSpace(rawString(r.fields, fieldWorkspaceID)) }

func (r Record) metadata(names []string) map[string]any {
	meta := map[string]any{fieldOAuthProvider: OAuthProvider}
	for _, name := range names {
		var value any
		if raw, ok := r.fields[name]; ok && json.Unmarshal(raw, &value) == nil {
			meta[name] = value
		}
	}
	return meta
}

func (r Record) fieldNames() []string {
	names := make([]string, 0, len(r.fields))
	for name := range r.fields {
		names = append(names, name)
	}
	return names
}

func (r Record) attributes(baseURL string) map[string]string {
	// Setting compat_name makes CPA prefix the executor key with openai-compatible-,
	// so it no longer matches the opendesign provider. base_url is sufficient.
	attrs := map[string]string{
		fieldAPIKey:        r.APIKey(),
		"auth_kind":        authKindAPIKey,
		"base_url":         baseURL,
		fieldOAuthProvider: OAuthProvider,
	}
	// CPA applies OAuth model aliases only to signed-in credentials.
	if r.ControlKey() != "" {
		attrs["auth_kind"] = "oauth"
	}
	if id := r.WorkspaceID(); id != "" {
		attrs["header:X-Vela-Workspace-Id"] = id
	}
	return attrs
}

func (r Record) authData(baseURL string, metadata map[string]any) pluginapi.AuthData {
	return pluginapi.AuthData{
		Provider:    ProviderType,
		ID:          r.fileName,
		FileName:    r.fileName,
		Label:       rawString(r.fields, fieldLabel),
		Prefix:      rawString(r.fields, fieldPrefix),
		ProxyURL:    rawString(r.fields, fieldProxyURL),
		Disabled:    rawBool(r.fields, fieldDisabled),
		StorageJSON: r.Raw(),
		Metadata:    metadata,
		Attributes:  r.attributes(baseURL),
	}
}

// AuthData converts r into the host auth record used by auth.parse and
// model registration. Secrets stay in StorageJSON and Attributes.
func (r Record) AuthData(baseURL string) pluginapi.AuthData {
	return r.authData(baseURL, r.metadata(hostFields))
}

// LoginAuthData is AuthData for a completed sign-in. When saving it, CPA fills
// metadata gaps from the file being replaced, so every field must be present or
// the previous keys would win.
func (r Record) LoginAuthData(baseURL string) pluginapi.AuthData {
	return r.authData(baseURL, r.metadata(r.fieldNames()))
}

func (r Record) cloneFields() map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(r.fields)+8)
	for key, value := range r.fields {
		out[key] = append([]byte(nil), value...)
	}
	return out
}

func setField(fields map[string]json.RawMessage, key string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode auth field %s", key)
	}
	fields[key] = encoded
	return nil
}

// ApplySignIn returns a record with sign-in fields changed and all other
// existing fields preserved. A freshly created record starts from New.
func (r Record) ApplySignIn(in SignIn) (Record, error) {
	fields := r.cloneFields()
	updates := map[string]any{
		fieldType:          ProviderType,
		fieldOAuthProvider: OAuthProvider,
		fieldAPIKey:        in.APIKey,
		fieldControlKey:    in.ControlKey,
		fieldUserID:        in.UserID,
		fieldLoggedInAt:    in.LoggedInAt,
	}
	if id := strings.TrimSpace(in.ControlKeyID); id != "" {
		updates[fieldControlKeyID] = id
	}
	if value := strings.TrimSpace(in.Email); value != "" {
		updates[fieldEmail] = value
	}
	if value := strings.TrimSpace(in.UserName); value != "" {
		updates[fieldUserName] = value
	}
	if value := strings.TrimSpace(in.APIURL); value != "" {
		updates[fieldAPIURL] = value
	}
	if value := strings.TrimSpace(in.WorkspaceID); value != "" {
		updates[fieldWorkspaceID] = value
		updates[fieldWorkspaceName] = in.WorkspaceName
	}
	for key, value := range updates {
		if err := setField(fields, key, value); err != nil {
			return Record{}, err
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return Record{}, errors.New("encode auth record")
	}
	return Parse(r.fileName, raw)
}

// WithNextModelRevision returns the file with its model revision increased.
func (r Record) WithNextModelRevision() ([]byte, error) {
	var revision int64
	_ = json.Unmarshal(r.fields[fieldModelRevision], &revision)
	fields := r.cloneFields()
	if err := setField(fields, fieldModelRevision, revision+1); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, errors.New("encode auth record")
	}
	return raw, nil
}

// UserFileName derives the stable auth file name for one OpenDesign user id.
func UserFileName(userID string) string {
	sum := sha256.Sum256([]byte("opendesign-user:" + userID))
	return "opendesign-" + hex.EncodeToString(sum[:16]) + authFileSuffix
}
