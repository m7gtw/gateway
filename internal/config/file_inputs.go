package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// File inputs. Gemini bills a document by the pages, sheets and
// layers it tokenizes, so a request that names a slice pays for the slice
// only. gemini_file_inputs maps the file parts of the translated routes
// onto Gemini's own part; gemini_file_defaults gives an alias a default
// slice and resolution for the file parts that name none.

// FileInputsConfig is the file_inputs block: read on every request, so a
// change applies without a restart.
type FileInputsConfig struct {
	// ReferencePrefixes are the references a caller may name as a file the
	// provider reads itself: gs://bucket/ (or gs://bucket/path/) prefixes,
	// read with the gateway's own credentials, and the two Files API
	// prefixes, which name files of the provider project. Empty: none, and
	// a file must be sent inline.
	ReferencePrefixes []string `yaml:"reference_prefixes,omitempty" json:"reference_prefixes,omitempty"`
	// PageTokens is the ceiling a budget reserves per page of a bounded
	// page range at medium resolution (64..8192; default 560, the
	// provider's documented page cost). Low resolution reserves half of
	// it and high twice; the charge settles on the usage the answer
	// reports.
	PageTokens int `yaml:"page_tokens,omitempty" json:"page_tokens,omitempty"`
}

const (
	// DefaultFilePageTokens is the documented cost of one page image at
	// medium resolution on Gemini 3 and later.
	DefaultFilePageTokens = 560
	minFilePageTokens     = 64
	maxFilePageTokens     = 8192
	// MaxFilePage is the largest page the provider accepts in one office
	// document (2,000 pages or slides).
	MaxFilePage = 2000
	// MaxFileSheet bounds sheet_index; the provider documents no limit
	// other than the workbook's own tab count.
	MaxFileSheet = 10000
)

// GeminiFilePrefixes are the two spellings of a Files API reference.
var GeminiFilePrefixes = []string{"https://generativelanguage.googleapis.com/v1beta/files/", "https://generativelanguage.googleapis.com/v1/files/"}

// EffectivePageTokens is the per-page reservation ceiling at medium
// resolution.
func (f FileInputsConfig) EffectivePageTokens() int {
	if f.PageTokens == 0 {
		return DefaultFilePageTokens
	}
	return f.PageTokens
}

// FileResolutions, DocumentLayers and SpreadsheetLayers are the values the
// provider documents, in the lower-case spelling of the Interactions API;
// GenerateContent spells them in upper case.
var (
	FileResolutions   = []string{"low", "medium", "high"}
	DocumentLayers    = []string{"page_image", "page_text"}
	SpreadsheetLayers = []string{"data", "formulas", "visual"}
)

var fileVisibleCells = lazyregexp.New(`^[A-Za-z]{1,3}[1-9][0-9]{0,6}(:[A-Za-z]{1,3}[1-9][0-9]{0,6})?$`)

// ValidVisibleCells accepts an A1-style cell or range ("B5", "A1:G40").
func ValidVisibleCells(v string) bool { return fileVisibleCells.MatchString(v) }

// FileDefaults is models[].file_defaults: the slice and resolution a file
// part gets when the request names none (gemini_file_defaults). A value
// the request names always wins, so the defaults bound cost without
// hiding anything a caller asks for.
type FileDefaults struct {
	// Resolution is low, medium or high.
	Resolution string `yaml:"resolution,omitempty" json:"resolution,omitempty"`
	// StartPage and EndPage are the 1-indexed, inclusive page range of a
	// document. One alone is valid: the provider defaults the other to the
	// first or the last page.
	StartPage int `yaml:"start_page,omitempty" json:"start_page,omitempty"`
	EndPage   int `yaml:"end_page,omitempty" json:"end_page,omitempty"`
	// DocumentLayers are page_image and page_text.
	DocumentLayers []string `yaml:"document_layers,omitempty" json:"document_layers,omitempty"`
	// SheetIndex is the 1-indexed sheet of a spreadsheet.
	SheetIndex int `yaml:"sheet_index,omitempty" json:"sheet_index,omitempty"`
	// VisibleCells is an A1-style cell or range.
	VisibleCells string `yaml:"visible_cells,omitempty" json:"visible_cells,omitempty"`
	// SpreadsheetLayers are data, formulas and visual.
	SpreadsheetLayers []string `yaml:"spreadsheet_layers,omitempty" json:"spreadsheet_layers,omitempty"`
}

// CloneFileDefaults returns an independent copy.
func CloneFileDefaults(d *FileDefaults) *FileDefaults {
	if d == nil {
		return nil
	}
	out := *d
	out.DocumentLayers = slices.Clone(d.DocumentLayers)
	out.SpreadsheetLayers = slices.Clone(d.SpreadsheetLayers)
	return &out
}

// Document reports a default that slices documents.
func (d *FileDefaults) Document() bool {
	return d != nil && (d.StartPage != 0 || d.EndPage != 0 || len(d.DocumentLayers) > 0)
}

// Spreadsheet reports a default that slices spreadsheets.
func (d *FileDefaults) Spreadsheet() bool {
	return d != nil && (d.SheetIndex != 0 || d.VisibleCells != "" || len(d.SpreadsheetLayers) > 0)
}

func validLayers(given, allowed []string) bool {
	seen := map[string]bool{}
	for _, layer := range given {
		if !slices.Contains(allowed, layer) || seen[layer] {
			return false
		}
		seen[layer] = true
	}
	return true
}

// validateFileDefaults checks models[].file_defaults whatever the flag
// says, so turning it on never activates a value that was never valid.
func validateFileDefaults(m Model) error {
	d := m.FileDefaults
	if d == nil {
		return nil
	}
	if m.AutoRoute != nil || m.IsAlias() {
		return fmt.Errorf("model %q: file_defaults applies to the alias that serves the request, not to an auto route or an alias_of entry", m.ID)
	}
	if d.Resolution != "" && !slices.Contains(FileResolutions, d.Resolution) {
		return fmt.Errorf("model %q: file_defaults.resolution must be low, medium or high", m.ID)
	}
	if d.StartPage < 0 || d.StartPage > MaxFilePage {
		return fmt.Errorf("model %q: file_defaults.start_page must be 1-%d", m.ID, MaxFilePage)
	}
	if d.EndPage < 0 || d.EndPage > MaxFilePage || (d.EndPage != 0 && d.EndPage < d.StartPage) {
		return fmt.Errorf("model %q: file_defaults.end_page must be 1-%d and not before start_page", m.ID, MaxFilePage)
	}
	if !validLayers(d.DocumentLayers, DocumentLayers) {
		return fmt.Errorf("model %q: file_defaults.document_layers entries are page_image and page_text, each once", m.ID)
	}
	if d.SheetIndex < 0 || d.SheetIndex > MaxFileSheet {
		return fmt.Errorf("model %q: file_defaults.sheet_index must be 1-%d", m.ID, MaxFileSheet)
	}
	if d.VisibleCells != "" && !ValidVisibleCells(d.VisibleCells) {
		return fmt.Errorf("model %q: file_defaults.visible_cells must be an A1-style cell or range such as A1:G40", m.ID)
	}
	if !validLayers(d.SpreadsheetLayers, SpreadsheetLayers) {
		return fmt.Errorf("model %q: file_defaults.spreadsheet_layers entries are data, formulas and visual, each once", m.ID)
	}
	if d.Resolution == "" && !d.Document() && !d.Spreadsheet() {
		return fmt.Errorf("model %q: file_defaults needs at least one default", m.ID)
	}
	return nil
}

// ValidateFileInputs checks the file_inputs block, even with the flags off.
func (c *Config) ValidateFileInputs() error {
	f := c.FileInputs
	if f.PageTokens != 0 && (f.PageTokens < minFilePageTokens || f.PageTokens > maxFilePageTokens) {
		return fmt.Errorf("file_inputs.page_tokens must be from %d to %d", minFilePageTokens, maxFilePageTokens)
	}
	if len(f.ReferencePrefixes) > 64 {
		return errors.New("file_inputs.reference_prefixes accepts at most 64 prefixes")
	}
	for _, p := range f.ReferencePrefixes {
		if slices.Contains(GeminiFilePrefixes, p) {
			continue
		}
		rest, ok := strings.CutPrefix(p, "gs://")
		bucket, _, slash := strings.Cut(rest, "/")
		if !ok || bucket == "" || !slash || !strings.HasSuffix(p, "/") || strings.ContainsAny(p, " ?#*") {
			return errors.New("file_inputs.reference_prefixes entries must be gs://bucket/ prefixes ending in /, or a Files API prefix (https://generativelanguage.googleapis.com/v1beta/files/)")
		}
	}
	return nil
}
