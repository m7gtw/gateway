// Command go-test-times refreshes the race shard weights from one complete
// GitHub Actions race round. Run from the repository root, with log names
// relative to --logs-dir=DIR (default: current directory).
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const gateway = "github.com/m7gtw/gateway/internal/gateway"
const output = "scripts/go-test-times.json"
const source = "Seconds measured in a complete hosted Linux race round. Gateway groups run sequentially. Package times are scaled by 0.375 for concurrent execution. Written by go run ./scripts/go-test-times."

var shardLine = regexp.MustCompile(`^PART: ([0-9]+)/([0-9]+)$`)
var groupLine = regexp.MustCompile(`^Go gateway group ([0-9]+)/([0-9]+): [0-9]+ runnable functions$`)
var okLine = regexp.MustCompile(`^ok\s+(\S+)\s+([0-9]+(?:\.[0-9]+)?)s$`)
var timestamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z `)

type record struct {
	Source   string             `json:"source"`
	Packages map[string]float64 `json:"packages"`
	Groups   map[string]float64 `json:"gateway_groups"`
}

type round struct {
	record
	total      int
	shardCount int
	shards     map[int]bool
}

func (r *round) readLog(reader io.Reader) error {
	scan := bufio.NewScanner(reader)
	scan.Buffer(make([]byte, 4096), 16<<20)
	pending := ""
	part := 0
	for scan.Scan() {
		line := strings.TrimSpace(timestamp.ReplaceAllString(scan.Text(), ""))
		if m := shardLine.FindStringSubmatch(line); m != nil {
			n, nErr := strconv.Atoi(m[1])
			count, countErr := strconv.Atoi(m[2])
			if nErr != nil || countErr != nil || n < 1 || n > count || (r.shardCount != 0 && count != r.shardCount) || (part != 0 && part != n) {
				return fmt.Errorf("inconsistent shard identity %q", line)
			}
			r.shardCount, part = count, n
			continue
		}
		if line == "FAIL" || strings.HasPrefix(line, "FAIL\t") || strings.HasPrefix(line, "FAIL ") || strings.HasPrefix(line, "--- FAIL") {
			return errors.New("log contains a failed test")
		}
		if m := groupLine.FindStringSubmatch(line); m != nil {
			num, numErr := strconv.Atoi(m[1])
			total, totalErr := strconv.Atoi(m[2])
			if numErr != nil || totalErr != nil || num < 1 || num > total || (r.total != 0 && r.total != total) || pending != "" {
				return fmt.Errorf("inconsistent gateway group %s", line)
			}
			r.total, pending = total, strconv.Itoa(num)
			continue
		}
		m := okLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		seconds, err := strconv.ParseFloat(m[2], 64)
		if err != nil || math.IsInf(seconds, 0) {
			return fmt.Errorf("invalid duration %q", m[2])
		}
		table, key := r.Packages, m[1]
		if key == gateway {
			if pending == "" {
				return errors.New("gateway result without a group")
			}
			table, key, pending = r.Groups, pending, ""
		} else {
			seconds *= 0.375
		}
		if _, duplicate := table[key]; duplicate {
			return fmt.Errorf("duplicate result for %s", key)
		}
		value, err := strconv.ParseFloat(strconv.FormatFloat(seconds, 'f', 1, 64), 64)
		if err != nil {
			return err
		}
		table[key] = value
	}
	if err := scan.Err(); err != nil {
		return err
	}
	if part == 0 || r.shards[part] {
		return errors.New("missing or duplicate race shard identity")
	}
	r.shards[part] = true
	if pending != "" {
		return fmt.Errorf("missing gateway result for group %s", pending)
	}
	return nil
}

func collect(dir string, logs []string) (record, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return record{}, err
	}
	defer root.Close()
	r := round{record: record{source, map[string]float64{}, map[string]float64{}}, shards: map[int]bool{}}
	for _, name := range logs {
		f, err := root.Open(name)
		if err != nil {
			return record{}, err
		}
		err = r.readLog(f)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return record{}, fmt.Errorf("%s: %w", name, errors.Join(err, closeErr))
		}
	}
	if len(r.shards) != r.shardCount || r.total == 0 || len(r.Groups) != r.total || len(r.Packages) == 0 {
		return record{}, errors.New("missing packages or gateway groups in the supplied logs")
	}
	return r.record, nil
}

func run(args []string, stdout io.Writer) error {
	var logs []string
	dir := "."
	write := false
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--logs-dir="):
			dir = strings.TrimPrefix(arg, "--logs-dir=")
		case arg == "--write":
			write = true
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown option %s", arg)
		default:
			logs = append(logs, arg)
		}
	}
	rec, err := collect(dir, logs)
	if err != nil {
		return err
	}
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(rec); err != nil {
		return err
	}
	if !write {
		_, err := stdout.Write(data.Bytes())
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(output), ".race-times-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data.Bytes())
	if err = errors.Join(err, f.Chmod(0644), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), output)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "go-test-times:", err)
		os.Exit(1)
	}
}
