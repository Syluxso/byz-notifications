package main

import "testing"

func TestNormalizeDBURL(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		user string
		pass string
		want string
	}{
		{
			name: "empty",
			raw:  "",
			want: "",
		},
		{
			name: "postgres url keeps implicit sslmode",
			raw:  "postgres://app:pw@127.0.0.1:5432/notifications",
			want: "postgres://app:pw@127.0.0.1:5432/notifications",
		},
		{
			name: "postgres url preserves explicit sslmode",
			raw:  "postgres://app:pw@127.0.0.1:5432/notifications?sslmode=require",
			want: "postgres://app:pw@127.0.0.1:5432/notifications?sslmode=require",
		},
		{
			name: "jdbc url with env creds",
			raw:  "jdbc:postgresql://127.0.0.1:5432/notifications",
			user: "alice",
			pass: "secret",
			want: "postgres://alice:secret@127.0.0.1:5432/notifications",
		},
		{
			name: "bare jdbc url falls back to Java db/db defaults",
			raw:  "jdbc:postgresql://127.0.0.1:5432/notifications",
			want: "postgres://db:db@127.0.0.1:5432/notifications",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeDBURL(tc.raw, tc.user, tc.pass); got != tc.want {
				t.Fatalf("normalizeDBURL(%q, %q, %q) = %q, want %q", tc.raw, tc.user, tc.pass, got, tc.want)
			}
		})
	}
}
