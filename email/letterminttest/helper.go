// Package letterminttest provides test helpers for the lettermint package.
package letterminttest

import (
	"testing"

	"maragu.dev/env"

	"maragu.dev/glue/email"
	"maragu.dev/glue/email/lettermint"
	"maragu.dev/glue/model"
)

// NewSender for testing, a [lettermint.Sender] configured from the environment once ../.env.test is
// loaded into it, with defaults for anything unset. It skips the test under -short.
func NewSender(t *testing.T) *lettermint.Sender {
	t.Helper()

	if testing.Short() {
		t.SkipNow()
	}

	_ = env.Load("../.env.test")

	return lettermint.NewSender(lettermint.NewSenderOptions{
		AppName:                   env.GetStringOrDefault("APP_NAME", "Test"),
		BaseURL:                   env.GetStringOrDefault("BASE_URL", "http://localhost:8080"),
		Emails:                    email.GetTemplates(),
		Key:                       env.GetStringOrDefault("LETTERMINT_KEY", "test"),
		ReplyToEmailAddress:       model.EmailAddress(env.GetStringOrDefault("REPLY_TO_EMAIL_ADDRESS", "support@example.com")),
		ReplyToEmailName:          env.GetStringOrDefault("REPLY_TO_EMAIL_NAME", "Support"),
		TransactionalEmailAddress: model.EmailAddress(env.GetStringOrDefault("TRANSACTIONAL_EMAIL_ADDRESS", "transactional@example.com")),
		TransactionalEmailName:    env.GetStringOrDefault("TRANSACTIONAL_EMAIL_NAME", "Transactional"),
	})
}
