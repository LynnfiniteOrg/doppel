package fakes

import (
	"github.com/LynnfiniteOrg/doppel/internal/fakes/anthropic"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/captcha"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fcm"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/gcal"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/github"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/httpfake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mail"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailgun"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/oidc"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/openai"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/paddle"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/paypal"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/postmark"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/s3"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/sendgrid"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/ses"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/slack"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/sms"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/stripe"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/upstash"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhooks"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webpush"
)

var registered = []fake.Kind{
	httpfake.Kind,
	stripe.Kind,
	mail.Kind,
	sms.Kind,
	s3.Kind,
	anthropic.Kind,
	captcha.Kind,
	fcm.Kind,
	gcal.Kind,
	github.Kind,
	mailgun.Kind,
	oidc.Kind,
	openai.Kind,
	paddle.Kind,
	paypal.Kind,
	postmark.Kind,
	sendgrid.Kind,
	ses.Kind,
	slack.Kind,
	upstash.Kind,
	webhooks.Kind,
	webpush.Kind,
}
