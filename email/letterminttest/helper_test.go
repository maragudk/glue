package letterminttest_test

import (
	"testing"

	"maragu.dev/glue/email/letterminttest"
)

func TestNewSender(t *testing.T) {
	t.Run("can create a new sender", func(t *testing.T) {
		letterminttest.NewSender(t)
	})
}
