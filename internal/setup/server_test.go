package setup

import "testing"

func TestValidateExposeSecurity(t *testing.T) {
	token := "0123456789abcdef"
	cases := []struct {
		name string
		opts Options
		want bool
	}{
		{"local install", Options{}, false},
		{"remote without token", Options{Expose: true}, true},
		{"remote without TLS", Options{Expose: true, AccessToken: token}, true},
		{"remote behind acknowledged proxy", Options{Expose: true, AccessToken: token, TLSReverseProxy: true}, false},
		{"certificate without key", Options{Expose: true, AccessToken: token, TLSCertFile: "cert.pem"}, true},
	}
	for _, testCase := range cases {
		if err := validateExposeSecurity(testCase.opts); (err != nil) != testCase.want {
			t.Fatalf("%s: error = %v", testCase.name, err)
		}
	}
}
