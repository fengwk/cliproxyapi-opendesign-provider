package legacy

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestUpgradeRewritesOnlyLegacyOpenDesignFiles(t *testing.T) {
	const rest = `"api_key":"sk-amr-key","control_key":"ck","label":"Work","priority":3,"disabled":true,"unknown":{"keep":[1]}`
	const current = `{"type":"opendesign","oauth_provider":"opendesign",` + rest + `}`
	for name, raw := range map[string]string{
		"v0.1.3":         `{"type":"openai-compatible-opendesign","oauth_provider":"opendesign",` + rest + `}`,
		"original type":  `{"type":"opendesign",` + rest + `}`,
		"chat mode":      `{"type":"openai-compatible-opendesign","oauth_provider":"opendesign","mode":"chat",` + rest + `}`,
		"responses mode": `{"type":"codex","oauth_provider":"opendesign","mode":"responses",` + rest + `}`,
		"messages mode":  `{"type":"claude","oauth_provider":"opendesign","mode":"messages",` + rest + `}`,
	} {
		upgraded, changed := Upgrade([]byte(raw))
		if !changed || !sameJSON(t, upgraded, []byte(current)) {
			t.Errorf("%s: changed=%v file=%s", name, changed, upgraded)
		}
	}
	for name, raw := range map[string]string{
		"current file":  current,
		"native codex":  `{"type":"codex","mode":"x","access_token":"secret"}`,
		"native claude": `{"type":"claude","access_token":"secret"}`,
		"invalid JSON":  `{`,
	} {
		if got, changed := Upgrade([]byte(raw)); changed || string(got) != raw {
			t.Errorf("%s was modified: %s", name, got)
		}
	}
}

func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var left, right any
	if err := json.Unmarshal(a, &left); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &right); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(left, right)
}
