package policy

import (
	"errors"
	"testing"
)

func TestEncryptionContentRespectsLevel(t *testing.T) {
	cases := []struct {
		name      string
		level     Level
		requested bool
		want      bool
		wantErr   error
	}{
		{"required default", LevelRequired, false, true, nil},
		{"required requested", LevelRequired, true, true, nil},
		{"allowed unencrypted", LevelAllowed, false, false, nil},
		{"allowed encrypted", LevelAllowed, true, true, nil},
		{"forbidden unencrypted", LevelForbidden, false, false, nil},
		{"forbidden encrypted", LevelForbidden, true, false, ErrEncryptionForbidden},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			content, err := EncryptionContent(testCase.level, testCase.requested)
			if testCase.wantErr != nil {
				if !errors.Is(err, testCase.wantErr) {
					t.Fatalf("error = %v, want %v", err, testCase.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if (content != nil) != testCase.want {
				t.Fatalf("encrypted = %v, want %v", content != nil, testCase.want)
			}
			if content != nil && content["algorithm"] != EncryptionAlg {
				t.Fatalf("algorithm = %v, want %s", content["algorithm"], EncryptionAlg)
			}
		})
	}
}

func TestResolveE2EESpaceOverrideWins(t *testing.T) {
	space := LevelAllowed
	if got := ResolveE2EE(LevelForbidden, &space); got != LevelAllowed {
		t.Fatalf("resolved = %s, want allowed", got)
	}
	if got := ResolveE2EE(LevelForbidden, nil); got != LevelForbidden {
		t.Fatalf("resolved = %s, want forbidden", got)
	}
}

func TestParseLevelRejectsUnknown(t *testing.T) {
	if _, err := ParseLevel("mandatory"); !errors.Is(err, ErrUnknownLevel) {
		t.Fatalf("error = %v, want ErrUnknownLevel", err)
	}
}
