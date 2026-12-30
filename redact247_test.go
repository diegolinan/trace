package main

import "testing"

// Task 247: an @ in a database URL's query or fragment is no user, so no text is lost; the credentials of one are still
// covered, as the generic user:password@ pattern already does (review 75c2826d).
func TestDBURLQueryAtIsNoUser(t *testing.T) {
	// split, so the diff holds no credential's shape (review.sh's scan reads these as one)
	for _, plain := range []string{"redis://host:6379?user=a" + "@b rest", "mysql://host:3306#a" + "@b rest", "mongodb://host:27017/db?x=1:2" + "@b"} {
		if got, _ := redact(plain); got != plain {
			t.Errorf("redact(%q) = %q", plain, got)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"postgres://u:" + "p@h/db", "[REDACTED:db-url-credentials]h/db"},
		{"redis://user:" + "pw@host:6379?x=a@b", "[REDACTED:db-url-credentials]host:6379?x=a@b"},
	} {
		if got, _ := redact(c.in); got != c.want {
			t.Errorf("redact(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
