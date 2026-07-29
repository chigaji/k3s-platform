package secret

import (
	"fmt"
	"strings"
	"testing"
)

func TestValueCopiesInputAndDestroys(t *testing.T) {
	input := []byte("credential")
	v := New(input)
	input[0] = 'X'

	got := v.Copy()
	if string(got) != "credential" {
		t.Fatalf("Copy() = %q, want original input", got)
	}
	got[0] = 'Y'
	if string(v.Copy()) != "credential" {
		t.Fatal("Copy returned the owned buffer")
	}

	v.Destroy()
	if !v.Destroyed() {
		t.Fatal("Destroyed() = false after Destroy")
	}
	if got := v.Copy(); got != nil {
		t.Fatalf("Copy() after Destroy = %q, want nil", got)
	}
}

func TestValueFormattingIsRedacted(t *testing.T) {
	v := New([]byte("do-not-print"))
	for _, formatted := range []string{
		fmt.Sprint(v),
		fmt.Sprintf("%+v", v),
		fmt.Sprintf("%#v", v),
		fmt.Sprintf("%x", v),
	} {
		if formatted != redacted {
			t.Fatalf("formatted Value = %q, want %q", formatted, redacted)
		}
		if strings.Contains(formatted, "do-not-print") {
			t.Fatal("formatted Value exposed secret")
		}
	}
}
