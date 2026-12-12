package config

import "testing"

func TestParseOrigins(t *testing.T) {
	origins, err := parseOrigins("https://app.example.com, http://localhost:5173")
	if err != nil {
		t.Fatal(err)
	}
	if len(origins) != 2 || origins[0] != "https://app.example.com" || origins[1] != "http://localhost:5173" {
		t.Fatalf("origins = %#v", origins)
	}
	if _, err := parseOrigins("http://app.example.com"); err == nil {
		t.Fatal("plain HTTP origin accepted")
	}
	if _, err := parseOrigins("https://app.example.com/path"); err == nil {
		t.Fatal("origin with path accepted")
	}
}
