package deepseek

import "testing"

func TestOfficialCatalogNativeInsertion(t *testing.T) {
	for _, tt := range []struct {
		base, id string
		native   bool
	}{
		{defaultBaseURL, "deepseek-flash", true},
		{defaultBaseURL + "/v1", "deepseek-v4-pro", true},
		{defaultBaseURL + "/beta", "deepseek-v4-pro", true},
		{defaultBaseURL, "future-model", false},
		{"https://example.test", "deepseek-v4-pro", false},
		{defaultBaseURL + "/custom", "deepseek-flash", false},
	} {
		caps := capabilityFor(tt.base, modelCard{ID: tt.id})
		if caps.CanAutocomplete != tt.native || (caps.FIMFormat == "deepseek-fim" && caps.CompletionMode == "fim") != tt.native {
			t.Errorf("%s %s: unexpected FIM contract %+v", tt.base, tt.id, caps)
		}
	}
}
