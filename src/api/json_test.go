package api

import (
	"fmt"
	"testing"
)

func TestUnexpectedValueIsAnError(t *testing.T) {
	body := `{"success":true,"profiles":[{"profile_id":"p","members":{"m":{"experimentation":{"simon":{"attempts_1":%s}}}}}]}`
	for value, wantErr := range map[string]bool{"3": false, `"three"`: true, "null": true} {
		_, err := parseProfiles([]byte(fmt.Sprintf(body, value)))
		if (err != nil) != wantErr {
			t.Errorf("attempts_1 = %s: err = %v", value, err)
		}
	}
}
