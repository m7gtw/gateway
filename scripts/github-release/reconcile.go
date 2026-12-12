package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// A release create request can time out after the server commits it. A retry
// reads the tag, release and asset list. It never edits a remote object.
func reconcile(ctx context.Context, gh gitHub, opt options, notes string, assets *releaseAssets, out io.Writer) error {
	if assets == nil {
		return errors.New("no approved file inventory for reconciliation")
	}
	commit, err := remoteCommit(ctx, gh, opt.repo, opt.tag)
	if err != nil {
		return err
	}
	if commit != opt.commit {
		return errors.New("published tag identifies another commit")
	}
	prefix := "repos/" + opt.repo + "/releases/"
	raw, _, err := gh(ctx, "api", prefix+"tags/"+opt.tag, "--jq", "{id,tag_name,name,body,draft,prerelease}")
	if err != nil {
		return errors.New("cannot read the published release")
	}
	fields, err := objectOf([]byte(raw))
	if err != nil {
		return err
	}
	var id int64
	if json.Unmarshal(fields["id"], &id) != nil || id <= 0 {
		return errors.New("missing release ID")
	}
	version := opt.tag[1:]
	if stringField(fields, "tag_name") != opt.tag || stringField(fields, "name") != "m7gtw "+version || stringField(fields, "body") != notes ||
		string(fields["draft"]) != "false" || string(fields["prerelease"]) != strconv.FormatBool(strings.Contains(version, "-rc.")) {
		return errors.New("published tag, title, notes or release state differs from the approved release")
	}
	// There are at most 16 approved assets. A full first page of 100 is
	// already an extra-file failure, so a later page cannot conceal a match.
	raw, _, err = gh(ctx, "api", prefix+strconv.FormatInt(id, 10)+"/assets?per_page=100", "--jq", "[.[]|{name,size,state,digest}]")
	if err != nil {
		return errors.New("cannot read the published asset inventory")
	}
	var entries []json.RawMessage
	if json.Unmarshal([]byte(raw), &entries) != nil || len(entries) != len(assets.Files) {
		return errors.New("published asset inventory differs from the record")
	}
	wanted := make(map[string]fileEntry, len(assets.Files))
	for _, f := range assets.Files {
		wanted[f.Name] = f
	}
	for _, entry := range entries {
		data, err := objectOf(entry)
		if err != nil {
			return err
		}
		name := stringField(data, "name")
		f, ok := wanted[name]
		var size int64
		if !ok || json.Unmarshal(data["size"], &size) != nil || size != f.Size || stringField(data, "state") != "uploaded" || stringField(data, "digest") != "sha256:"+f.SHA {
			return fmt.Errorf("unverified published asset %q", name)
		}
		delete(wanted, name)
	}
	_, err = fmt.Fprintln(out, "https://github.com/"+opt.repo+"/releases/tag/"+opt.tag)
	return err
}
