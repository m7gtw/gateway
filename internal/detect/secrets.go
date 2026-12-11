package detect

import (
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// A Secret is one curated rule for a credential: a name operators list and
// read in counts, and a pattern anchored on the prefix its issuer gives
// every such credential. A rule without a fixed prefix does not belong here:
// it would match ordinary text.
type Secret struct {
	Name string
	Rule
	// Example is a synthetic value the rule finds, for the labeled cases
	// that measure it. It is assembled from pieces, so no scanner reads a
	// credential in this file, and its body is a visible repetition.
	Example string
}

func secret(name, pattern, example string, hints ...string) Secret {
	return Secret{Name: name, Rule: Rule{Re: lazyregexp.New(pattern), Hints: hints}, Example: example}
}

func rep(s string, n int) string { return strings.Repeat(s, n) }

// Secrets are the curated rules, in the order they run: cloud, source
// control, messaging, payment and AI-provider credentials, then signed
// tokens and URLs that carry a password. Inline guardrails offer each under
// its name and all of them as secret_key; the redaction of stored content
// runs all of them as SECRET.
var Secrets = []Secret{
	// An access key ID of a long-lived (AKIA) or temporary (ASIA) identity.
	// The temporary form must end there: a capitalized word that starts
	// with ASIA is not one.
	secret("aws_access_key", `\b(?:AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}\b)`, "AK"+"IA"+rep("EXAMPLE7", 2), "AKIA", "ASIA"),
	secret("google_api_key", `\bAIza[0-9A-Za-z_-]{35}`, "AI"+"za"+rep("Example", 5), "AIza"),
	secret("google_oauth_token", `\bya29\.[0-9A-Za-z_-]{30,}`, "ya"+"29."+rep("example0", 5), "ya29."),
	// A storage account key as it appears in a connection string: 64 bytes
	// in base64 after AccountKey=.
	secret("azure_storage_key", `\bAccountKey=[A-Za-z0-9+/]{86}==`, "Account"+"Key="+rep("Example0", 10)+"abcdef==", "AccountKey="),
	// Classic and fine-grained personal tokens, and OAuth, user-to-server,
	// server-to-server and refresh tokens.
	secret("github_token", `\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9]{22}_[A-Za-z0-9]{59})`, "gh"+"p_"+rep("example0", 5), "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"),
	secret("gitlab_token", `\bglpat-[A-Za-z0-9_-]{20,}`, "gl"+"pat-"+rep("example0", 3), "glpat-"),
	secret("slack_token", `\bxox[abprs]-[A-Za-z0-9-]{10,}`, "xo"+"xb-"+rep("example0", 3), "xoxa-", "xoxb-", "xoxp-", "xoxr-", "xoxs-"),
	// Secret and restricted keys, live and test mode.
	secret("stripe_key", `\b(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{24,}`, "sk"+"_live_"+rep("example0", 3), "sk_live_", "sk_test_", "rk_live_", "rk_test_"),
	// The sk- family several AI providers share, and the prefixes of the
	// providers that have their own.
	secret("ai_provider_key", `\b(?:sk-[A-Za-z0-9_-]{20,}|gsk_[A-Za-z0-9]{40,}|xai-[A-Za-z0-9]{40,}|r8_[A-Za-z0-9]{36,}|nvapi-[A-Za-z0-9_-]{40,})`, "sk"+"-proj-"+rep("example0", 5), "sk-", "gsk_", "xai-", "r8_", "nvapi-"),
	secret("huggingface_token", `\bhf_[A-Za-z0-9]{34,}`, "hf"+"_"+rep("example0", 5), "hf_"),
	// A signed JSON Web Token: a header and a payload that are both base64
	// of a JSON object ("eyJ" is `{"`), and a signature.
	secret("jwt", `\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`, "ey"+"J"+rep("example0", 2)+"."+"ey"+"J"+rep("example0", 2)+"."+rep("example0", 4), "eyJ"),
	// scheme://user:password@host, the form of a database or repository URL
	// with its credential inside. A documentation placeholder in the
	// password's place is not one, and neither is a port followed by more
	// text and an e-mail address (host:8080?to=ana@corp.io). The user and
	// the password hold no quote or angle bracket, which end a URL in JSON
	// and in markup.
	{Name: "credential_url", Rule: Rule{Re: lazyregexp.New(`\b[A-Za-z][A-Za-z0-9+.-]{1,30}://[^\s/:@"'<>]{1,64}:[^\s/@"'<>]{3,128}@[A-Za-z0-9.-]+`), Check: urlHasPassword, Needs: []string{"://", "@"}},
		Example: "postgres://billing:" + rep("Qz7k", 3) + "@db.internal"},
}

// PrivateKey is a PEM private key: the whole block when its end is there,
// so a mask takes the key material with the header, and the header alone
// when the end has not arrived (a stream window, a truncated paste). The
// body holds no run of five dashes, so a header cut short never reaches the
// end marker of another key further on.
var PrivateKey = Rule{
	Re:    lazyregexp.New(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----(?:(?:[^-]|-{1,4}[^-])*?-----END (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----)?`),
	Hints: []string{"PRIVATE KEY"},
}

func urlHasPassword(s string) bool {
	_, rest, ok := strings.Cut(s, "://")
	if !ok {
		return false
	}
	at := strings.LastIndexByte(rest, '@')
	_, password, ok := strings.Cut(rest[:max(at, 0)], ":")
	return ok && !Placeholder(password) && !portThenMore.MatchString(password)
}

// A port and then something that is not part of a number or a word: the
// "password" of host:8080;ana@corp.io.
var portThenMore = lazyregexp.New(`^\d{1,5}[^A-Za-z0-9]`)

// placeholderWords are what documentation writes where a secret goes.
var placeholderWords = map[string]bool{
	"password": true, "passwd": true, "pass": true, "pwd": true, "pw": true, "secret": true, "token": true,
	"key": true, "apikey": true, "api_key": true, "api-key": true, "credentials": true, "test": true,
	"foo": true, "bar": true, "none": true, "null": true, "true": true, "false": true,
}

// placeholderParts mark a longer stand-in: your-api-key, example-token.
var placeholderParts = []string{"example", "placeholder", "changeme", "change-me", "change_me", "redacted", "your-", "your_", "dummy", "xxxx", "****", "..."}

// A template or a reference to a variable, whole: ${DB_PASSWORD}, $TOKEN,
// <token>, {{key}}, [REDACTED:name], %s, %(name)s, %NAME%. A password that
// merely starts with one of these symbols is not one.
var placeholderTemplate = lazyregexp.New(`^(?:\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*|<[^>]*>|\{\{?[^}]*\}?\}|\[[^\]]*\]|%[sdv]|%\([A-Za-z_]+\)s|%[A-Za-z_][A-Za-z0-9_]*%)$`)

// Placeholder reports whether a value written where a secret goes is a
// stand-in for one: a template or a variable reference, one character
// repeated, or one of the words documentation uses.
func Placeholder(value string) bool {
	v := strings.ToLower(strings.TrimSpace(value))
	if len(v) < 3 || placeholderWords[v] || placeholderTemplate.MatchString(v) {
		return true
	}
	if strings.Trim(v, v[:1]) == "" {
		return true
	}
	for _, part := range placeholderParts {
		if strings.Contains(v, part) {
			return true
		}
	}
	return false
}
