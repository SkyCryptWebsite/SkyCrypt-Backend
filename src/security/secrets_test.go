package security

import "testing"

func TestRedactString(t *testing.T) {
	t.Cleanup(func() { LoadSecrets() }) // runs after the variables below are restored
	t.Setenv("DATABASE_URL", "postgres://user:database-password@db:5432/x")
	t.Setenv("REDIS_PASSWORD", "DEV")
	t.Setenv("HYPIXEL_DATA_SYNC", `[{"Name":"a","Key":"partner-key"}]`)
	LoadSecrets()

	for in, want := range map[string]string{
		"plain text, DEV kept":                          "plain text, DEV kept",
		"profiles:0123456789abcdef":                     "profiles:0123456789abcdef",
		"auth failed for database-password":             "auth failed for [REDACTED]",
		"sent partner-key":                              "sent [REDACTED]",
		"redis://u:p4ss@host/0":                         "redis://u:[REDACTED]@host/0",
		"GET /x?a=1&api_key=abc&b=2":                    "GET /x?a=1&api_key=[REDACTED]&b=2",
		"key=abc":                                       "key=[REDACTED]",
		`{"password":"abc","b":1}`:                      `{"password":"[REDACTED]","b":1}`,
		"Authorization: Bearer abc.def":                 "Authorization:[REDACTED]",
		"cookie: a=b; c=d":                              "cookie:[REDACTED]",
		"x-api-key: abc":                                "x-api-key: [REDACTED]",
		"https://discord.com/api/webhooks/1/abc failed": "https://discord.com/api/webhooks/[REDACTED] failed",
		"could not verify API key: Post failed":         "could not verify API key: Post failed",
		`Post "https://discord.com/api/webhooks/1/abc": connection refused`: `Post "https://discord.com/api/webhooks/[REDACTED]": connection refused`,
	} {
		if got := RedactString(in); got != want {
			t.Errorf("RedactString(%q) = %q, want %q", in, got, want)
		}
	}
}
