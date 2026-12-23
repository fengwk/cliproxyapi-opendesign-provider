package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	modeChat      = "chat"
	modeResponses = "responses"
	modeMessages  = "messages"

	authTypeField       = "type"
	oauthProviderField  = "oauth_provider"
	modeField           = "mode"
	apiKeyField         = "api_key"
	controlKeyField     = "control_key"
	controlKeyIDField   = "control_key_id"
	userIDField         = "user_id"
	emailField          = "email"
	userNameField       = "user_name"
	apiURLField         = "api_url"
	linkURLField        = "link_url"
	workspaceIDField    = "workspace_id"
	workspaceNameField  = "workspace_name"
	loggedInAtField     = "logged_in_at"
	expiresAtField      = "expires_at"
	tokenExpiriesField  = "token_expiries"
	modelRevisionField  = "model_revision"
	labelField          = "label"
	prefixField         = "prefix"
	proxyURLField       = "proxy_url"
	weightField         = "weight"
	priorityField       = "priority"
	noteField           = "note"
	disabledField       = "disabled"
	authFileSuffix      = ".json"
	maxKeyLength        = 4096
	maxLabelLength      = 200
	maxAuthFileNameLen  = 256
	importedKeyPrefix   = "sk-amr-"
	authKindAPIKeyValue = "apikey"
)

var errInvalidMode = errors.New("opendesign auth mode must be chat, responses or messages")

// metadataPreservedFields are non-secret fields copied from the auth file into
// AuthData.Metadata so a host rewrite keeps them. Secrets (api_key, control_key)
// stay only in StorageJSON/Attributes and are never placed in Metadata.
var metadataPreservedFields = []string{
	labelField, prefixField, proxyURLField, weightField, priorityField, noteField, disabledField,
	emailField, userNameField, userIDField, workspaceIDField, workspaceNameField,
	apiURLField, linkURLField, controlKeyIDField, loggedInAtField, expiresAtField,
	tokenExpiriesField, modelRevisionField,
}

func decodeRawObject(raw []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errors.New("json object required")
	}
	return fields, nil
}

func rawStringValue(fields map[string]json.RawMessage, key string) string {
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

func rawBoolValue(fields map[string]json.RawMessage, key string) bool {
	raw, ok := fields[key]
	if !ok {
		return false
	}
	var value bool
	return json.Unmarshal(raw, &value) == nil && value
}

func rawOurs(fields map[string]json.RawMessage) bool {
	return rawStringValue(fields, authTypeField) == AuthIdentifier ||
		rawStringValue(fields, oauthProviderField) == AuthIdentifier
}

func isOursStorage(storage []byte) bool {
	if len(storage) == 0 {
		return false
	}
	fields, err := decodeRawObject(storage)
	return err == nil && rawOurs(fields)
}

func metadataIsOurs(meta map[string]any) bool {
	if len(meta) == 0 {
		return false
	}
	value, ok := meta[oauthProviderField].(string)
	return ok && strings.TrimSpace(value) == AuthIdentifier
}

func attributesAreOurs(attrs map[string]string) bool {
	return strings.TrimSpace(attrs[oauthProviderField]) == AuthIdentifier
}

// requestIsOurs identifies OpenDesign auths across host rewrites.
func requestIsOurs(meta map[string]any, attrs map[string]string, storage []byte) bool {
	return metadataIsOurs(meta) || attributesAreOurs(attrs) || isOursStorage(storage)
}

func parseModeFromRaw(fields map[string]json.RawMessage) (string, error) {
	raw, ok := fields[modeField]
	if !ok {
		return modeChat, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", errInvalidMode
	}
	switch value {
	case modeChat, modeResponses, modeMessages:
		return value, nil
	default:
		return "", errInvalidMode
	}
}

func validMode(value string) bool {
	return value == modeChat || value == modeResponses || value == modeMessages
}

func parseModeValue(value any) (string, error) {
	text, ok := value.(string)
	if !ok || !validMode(text) {
		return "", errInvalidMode
	}
	return text, nil
}

func modeFromMetadata(meta map[string]any) (string, bool) {
	if len(meta) == 0 {
		return "", false
	}
	raw, ok := meta[modeField]
	if !ok {
		return "", false
	}
	value, ok := raw.(string)
	if !ok || !validMode(value) {
		return "", false
	}
	return value, true
}

// isSafeAPIKey accepts a bounded printable ASCII token that can be placed in an
// Authorization header without whitespace or control characters.
func isSafeAPIKey(raw string) bool {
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

func apiKeyFromRaw(fields map[string]json.RawMessage) (string, error) {
	raw, ok := fields[apiKeyField]
	if !ok {
		return "", errors.New("opendesign auth record has no api key")
	}
	var key string
	if err := json.Unmarshal(raw, &key); err != nil || !isSafeAPIKey(key) {
		return "", errors.New("opendesign auth record has an invalid api key")
	}
	return key, nil
}

func controlKeyFromRaw(fields map[string]json.RawMessage) string {
	key := rawStringValue(fields, controlKeyField)
	if !isSafeAPIKey(key) {
		return ""
	}
	return key
}

func controlKeyFromStorage(storage []byte) string {
	fields, err := decodeRawObject(storage)
	if err != nil {
		return ""
	}
	return controlKeyFromRaw(fields)
}

func apiKeyFromStorage(storage []byte) string {
	fields, err := decodeRawObject(storage)
	if err != nil {
		return ""
	}
	key, err := apiKeyFromRaw(fields)
	if err != nil {
		return ""
	}
	return key
}

func apiKeyFromRequest(attrs map[string]string, storage []byte) (string, error) {
	if raw, ok := attrs[apiKeyField]; ok && raw != "" {
		if !isSafeAPIKey(raw) {
			return "", errors.New("selected auth has an invalid api key")
		}
		return raw, nil
	}
	key := apiKeyFromStorage(storage)
	if key == "" {
		return "", errors.New("selected auth has no api key")
	}
	return key, nil
}

func storedAccountAPIURL(fields map[string]json.RawMessage) string {
	raw := strings.TrimSpace(rawStringValue(fields, apiURLField))
	if raw == "" {
		return ""
	}
	normalized, err := validateOriginURL(raw, apiURLField)
	if err != nil {
		return ""
	}
	return normalized
}

func storedWorkspaceID(fields map[string]json.RawMessage) string {
	return strings.TrimSpace(rawStringValue(fields, workspaceIDField))
}

func metadataInt(meta map[string]any, key string) int64 {
	if len(meta) == 0 {
		return 0
	}
	switch value := meta[key].(type) {
	case int:
		return int64(value)
	case int64:
		return value
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0
		}
		return int64(value)
	case json.Number:
		parsed, _ := value.Int64()
		return parsed
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		return parsed
	default:
		return 0
	}
}

func metadataString(meta map[string]any, key string) string {
	if len(meta) == 0 {
		return ""
	}
	value, _ := meta[key].(string)
	return strings.TrimSpace(value)
}

func metadataBool(meta map[string]any, key string) bool {
	if len(meta) == 0 {
		return false
	}
	value, ok := meta[key].(bool)
	return ok && value
}

func buildMetadata(fields map[string]json.RawMessage, mode string) map[string]any {
	meta := make(map[string]any, len(metadataPreservedFields)+2)
	meta[modeField] = mode
	meta[oauthProviderField] = AuthIdentifier
	for _, key := range metadataPreservedFields {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			continue
		}
		switch key {
		case weightField, priorityField, modelRevisionField:
			switch number := value.(type) {
			case float64:
				if number == math.Trunc(number) && !math.IsInf(number, 0) && !math.IsNaN(number) {
					meta[key] = int64(number)
				}
			case json.Number:
				if parsed, err := number.Int64(); err == nil {
					meta[key] = parsed
				}
			}
		default:
			meta[key] = value
		}
	}
	return meta
}

func buildAuthAttributes(cfg Config, mode, apiKey string) map[string]string {
	attrs := map[string]string{
		apiKeyField:        apiKey,
		"auth_kind":        authKindAPIKeyValue,
		"base_url":         modelBaseURL(cfg, mode),
		oauthProviderField: AuthIdentifier,
	}
	if mode == modeChat {
		attrs["compat_name"] = CompatName
		attrs["provider_key"] = ProviderID
	}
	return attrs
}

func buildAuthData(fileName string, raw []byte, cfg Config) (pluginapi.AuthData, error) {
	fields, err := decodeRawObject(raw)
	if err != nil {
		return pluginapi.AuthData{}, errors.New("opendesign auth record has invalid JSON")
	}
	if !rawOurs(fields) {
		return pluginapi.AuthData{}, errors.New("auth record is not an OpenDesign credential")
	}
	mode, err := parseModeFromRaw(fields)
	if err != nil {
		return pluginapi.AuthData{}, err
	}
	apiKey, err := apiKeyFromRaw(fields)
	if err != nil {
		return pluginapi.AuthData{}, err
	}
	id := strings.TrimSpace(fileName)
	if id == "" {
		id = strings.TrimSpace(rawStringValue(fields, "id"))
	}
	if id == "" {
		return pluginapi.AuthData{}, errors.New("opendesign auth record has no stable id")
	}
	return pluginapi.AuthData{
		Provider:    providerForMode(mode),
		ID:          id,
		FileName:    id,
		Label:       rawStringValue(fields, labelField),
		Prefix:      rawStringValue(fields, prefixField),
		ProxyURL:    rawStringValue(fields, proxyURLField),
		Disabled:    rawBoolValue(fields, disabledField),
		StorageJSON: append([]byte(nil), raw...),
		Metadata:    buildMetadata(fields, mode),
		Attributes:  buildAuthAttributes(cfg, mode, apiKey),
	}, nil
}

// parseAuth claims only records whose type or oauth_provider is opendesign.
func parseAuth(req pluginapi.AuthParseRequest, cfg Config) (pluginapi.AuthParseResponse, error) {
	fields, err := decodeRawObject(req.RawJSON)
	if err != nil {
		if req.Provider == AuthIdentifier {
			return pluginapi.AuthParseResponse{}, errors.New("opendesign auth record has invalid JSON")
		}
		return pluginapi.AuthParseResponse{Handled: false}, nil
	}
	if !rawOurs(fields) {
		return pluginapi.AuthParseResponse{Handled: false}, nil
	}
	fileName := strings.TrimSpace(req.FileName)
	if fileName == "" {
		fileName = strings.TrimSpace(rawStringValue(fields, "id"))
	}
	if fileName == "" {
		return pluginapi.AuthParseResponse{}, errors.New("opendesign auth record has no stable id")
	}
	auth, err := buildAuthData(fileName, req.RawJSON, cfg)
	if err != nil {
		return pluginapi.AuthParseResponse{}, err
	}
	return pluginapi.AuthParseResponse{Handled: true, Auth: auth}, nil
}

// refreshAuth is a safe no-op: OpenDesign issues non-refreshable keys. Returning
// empty data lets the host copy the existing auth record unchanged.
func refreshAuth(req pluginapi.AuthRefreshRequest) pluginapi.AuthRefreshResponse {
	return pluginapi.AuthRefreshResponse{}
}

func stableUserFileName(userID string) string {
	sum := sha256.Sum256([]byte("opendesign-user:" + userID))
	return "opendesign-" + hex.EncodeToString(sum[:16]) + authFileSuffix
}

func keyFileName(key string) string {
	sum := sha256.Sum256([]byte("opendesign-key:" + key))
	return "opendesign-key-" + hex.EncodeToString(sum[:16]) + authFileSuffix
}

func safeAuthFileName(name string) bool {
	if name == "" || len(name) > maxAuthFileNameLen || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, authFileSuffix) {
		return false
	}
	base := strings.TrimSuffix(name, authFileSuffix)
	if base == "" || strings.Contains(base, "..") {
		return false
	}
	for _, r := range base {
		if r > unicode.MaxASCII || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return !strings.ContainsAny(name, `/\`)
}

func sanitizeLabel(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > maxLabelLength {
		value = value[:maxLabelLength]
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return value
}

func setRawField(fields map[string]json.RawMessage, key string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode field")
	}
	fields[key] = encoded
	return nil
}

func deleteRawField(fields map[string]json.RawMessage, key string) {
	delete(fields, key)
}

func marshalRawObject(fields map[string]json.RawMessage) ([]byte, error) {
	return json.Marshal(fields)
}

func rawIntField(fields map[string]json.RawMessage, key string) int64 {
	raw, ok := fields[key]
	if !ok {
		return 0
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil {
		var number float64
		if err := json.Unmarshal(raw, &number); err != nil {
			return 0
		}
		return int64(number)
	}
	return value
}
