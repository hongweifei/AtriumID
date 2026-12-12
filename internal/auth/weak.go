package auth

import "strings"

// weakPasswords is the built-in deny list for passwords that no complexity rule catches.
var weakPasswords = map[string]struct{}{}

func init() {
	for _, candidate := range []string{
		"password", "password1", "password123", "passw0rd", "p@ssw0rd", "p@ssword",
		"123456", "12345678", "123456789", "1234567890", "qwerty", "qwerty123",
		"abc123", "letmein", "welcome", "welcome1", "admin", "admin123", "administrator",
		"iloveyou", "monkey", "dragon", "sunshine", "princess", "football", "baseball",
		"master", "shadow", "superman", "batman", "trustno1", "starwars", "whatever",
		"changeme", "secret", "default", "temp1234", "test1234", "root", "toor",
		"qazwsx", "1q2w3e4r", "1qaz2wsx", "zaq12wsx", "asdfghjkl", "zxcvbnm",
		"michael", "jennifer", "jordan23", "hunter2", "access14", "flower",
		"hello123", "freedom", "ginger", "cheese", "summer2024", "winter2024",
		"spring2024", "autumn2024", "company", "corporate", "atrium",
	} {
		weakPasswords[candidate] = struct{}{}
	}
}

// IsWeakPassword reports a password from the built-in deny list, case-insensitively.
func IsWeakPassword(password string) bool {
	_, ok := weakPasswords[strings.ToLower(strings.TrimSpace(password))]
	return ok
}
