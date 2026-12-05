// Command skillsign is the offline publisher tool for skill signatures.
// It is not part of the gateway runtime: the server only verifies,
// with the public keys the operator lists in skill_signing.trusted_keys.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/m7gtw/gateway/internal/config"
)

const usage = `usage:
  skillsign keygen -private-key FILE        create a new private key FILE (0600) and print its public key
  skillsign sign -private-key FILE -key-id ID SKILL.json   print SKILL.json with a signature
  skillsign payload SKILL.json              print the exact bytes a signature covers
`

func readSkill(path string) (config.SkillDefinition, error) {
	raw, err := os.ReadFile(path) // #nosec G304 G703 -- operator-supplied path of a local CLI, not a request input
	if err != nil {
		return config.SkillDefinition{}, fmt.Errorf("cannot read skill file")
	}
	v, err := config.DecodeSkillJSON(bytes.TrimSpace(raw))
	if err != nil {
		return v, fmt.Errorf("skill file is not a valid skill definition: %v", err)
	}
	return v, nil
}

func readPrivate(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path) // #nosec G304 G703 -- operator-supplied path of a local CLI, not a request input
	if err != nil {
		return nil, fmt.Errorf("cannot read private key file")
	}
	seed, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("private key file must hold a base64 Ed25519 seed")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func execute(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("expected keygen, sign or payload")
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	private := f.String("private-key", "", "private key FILE")
	keyID := f.String("key-id", "", "trusted key ID the operator configured")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "keygen":
		if *private == "" || f.NArg() != 0 {
			return fmt.Errorf("keygen needs -private-key FILE and no other argument")
		}
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(*private, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G703 -- operator-supplied path of a local CLI, not a request input
		if err != nil {
			return fmt.Errorf("cannot create a new private key file (it must not exist)")
		}
		_, err = out.WriteString(base64.StdEncoding.EncodeToString(key.Seed()) + "\n")
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(map[string]string{"public_key": base64.StdEncoding.EncodeToString(pub)})
	case "sign":
		if *private == "" || *keyID == "" || f.NArg() != 1 {
			return fmt.Errorf("sign needs -private-key FILE -key-id ID and one SKILL.json")
		}
		v, err := readSkill(f.Arg(0))
		if err != nil {
			return err
		}
		key, err := readPrivate(*private)
		if err != nil {
			return err
		}
		v.Signature = nil
		signed := config.SignSkill(v, *keyID, key)
		if err = config.ValidateSkill(signed); err != nil {
			return err
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(signed)
	case "payload":
		if f.NArg() != 1 {
			return fmt.Errorf("payload needs one SKILL.json")
		}
		v, err := readSkill(f.Arg(0))
		if err != nil {
			return err
		}
		_, err = stdout.Write(config.SkillSigningPayload(v))
		return err
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func main() {
	if err := execute(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}
