package utility

import "strings"

// IsUUID reports whether uuid is 32 lowercase hex characters (no dashes). It runs several times per request, so it
// checks bytes instead of compiling a regex each call.
func IsUUID(uuid string) bool {
	if len(uuid) != 32 {
		return false
	}
	for i := 0; i < len(uuid); i++ {
		c := uuid[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// DashedUUID returns a UUID in the lowercase spelling with dashes, which Hypixel uses for profile IDs, and false for
// anything that isn't a UUID.
func DashedUUID(id string) (string, bool) {
	id = strings.ToLower(id)
	if len(id) == 36 && id[8] == '-' && id[13] == '-' && id[18] == '-' && id[23] == '-' {
		id = id[:8] + id[9:13] + id[14:18] + id[19:23] + id[24:]
	}
	if !IsUUID(id) {
		return "", false
	}
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:], true
}
