package jsontest_test

import (
	"testing"

	"github.com/Tangerg/acp/internal/jsontest"
)

func TestDataAfterTheDocumentIsRefused(t *testing.T) {
	if _, err := jsontest.Decode([]byte(`{} {}`)); err == nil {
		t.Fatal("a second document was ignored")
	}
}
