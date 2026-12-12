package main

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

var botMail = regexp.MustCompile(`^\p{Nd}+\+([A-Za-z0-9-]+\[bot\])@users\.noreply\.github\.com$`)

func neutral(name, email, role string) bool {
	if name == "m7gtw" && email == "noreply@m7gtw.com" || role == "committer" && name == "GitHub" && email == "noreply@github.com" {
		return true
	}
	m := botMail.FindStringSubmatch(email)
	return m != nil && m[1] == name
}
func (s *scan) commit(where, role, name, email string) error {
	if !neutral(name, email, role) {
		s.report(where, role+" name and address are not the project's neutral identity")
	}
	labels, err := findings(name+" "+email, s.rules)
	if err != nil {
		return err
	}
	for _, rule := range labels {
		s.report(where+": "+role+" identity", rule)
	}
	return nil
}
func (s *scan) readCommits(rd io.Reader) error {
	// Git's NUL record delimiter also separates the six fields in this fixed format.
	// Ordinary message text, including ASCII record/unit separators, remains data.
	r := bufio.NewReader(rd)
	for {
		var fields [6]string
		for i := range fields {
			v, err := r.ReadString(0)
			if err != nil {
				if i == 0 && v == "" && errors.Is(err, io.EOF) {
					return nil
				}
				return errors.New("incomplete Git commit metadata")
			}
			fields[i] = strings.TrimSuffix(v, "\x00")
		}
		sha := fields[0]
		if len(sha) != 40 && len(sha) != 64 {
			return errors.New("invalid Git object ID")
		}
		if _, err := hex.DecodeString(sha); err != nil {
			return errors.New("invalid Git object ID")
		}
		where := "commit " + sha[:12]
		if err := s.commit(where, "author", fields[1], fields[2]); err != nil {
			return err
		}
		if err := s.commit(where, "committer", fields[3], fields[4]); err != nil {
			return err
		}
		for i, line := range publicfiles.Lines(fields[5]) {
			labels, err := findings(line, s.rules)
			if err != nil {
				return err
			}
			for _, label := range labels {
				s.report(fmt.Sprintf("%s: message line %d", where, i+1), label)
			}
		}
	}
}
func (s *scan) commits(root *os.Root, revs string) error {
	cmd := publicfiles.Git(root.Name(), "log", "--no-notes", "--no-show-signature", "-z", "--format=%H%x00%an%x00%ae%x00%cn%x00%ce%x00%B", "--end-of-options", revs, "--")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("cannot open Git commit stream")
	}
	if err = cmd.Start(); err != nil {
		return errors.New("cannot start Git commit inspection")
	}
	scanErr := s.readCommits(stdout)
	stdout.Close()
	runErr := cmd.Wait()
	if scanErr != nil {
		return scanErr
	}
	if runErr != nil {
		return errors.New("cannot inspect requested Git revision range")
	}
	return nil
}
