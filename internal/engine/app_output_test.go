package engine

import (
	"reflect"
	"testing"
)

func TestOutputLines(t *testing.T) {
	got := outputLines("Invalid environment configuration:\r\n\n- A: required  \n   \n- B: required\n")
	want := []string{"Invalid environment configuration:", "- A: required", "- B: required"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if outputLines("\n \n") != nil {
		t.Fatal("blank output should give no lines")
	}
}
