package main

import (
	"archive/zip"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type row []any
type sheet struct {
	name         string
	rows         []row
	widths, wrap []int
	freeze       bool
}

//go:embed styles.xml
var styles string

const xmlIntro = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`
const schema = "http://schemas.openxmlformats.org/"
const spreadsheet = schema + "spreadsheetml/2006/main"
const rels = schema + "officeDocument/2006/relationships"
const packageRels = schema + "package/2006/relationships"

var escaped = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func col(n int) string {
	s := ""
	for n > 0 {
		n--
		s = string(rune('A'+n%26)) + s
		n /= 26
	}
	return s
}
func (s sheet) xml() string {
	var b strings.Builder
	fmt.Fprint(&b, xmlIntro, `<worksheet xmlns="`, spreadsheet, `"><sheetViews><sheetView workbookViewId="0"><pane xSplit="`)
	if s.freeze {
		b.WriteString(`1" ySplit="1" topLeftCell="B2`)
	} else {
		b.WriteString(`0" ySplit="1" topLeftCell="A2`)
	}
	b.WriteString(`" activePane="bottomRight" state="frozen"/></sheetView></sheetViews><cols>`)
	for i, w := range s.widths {
		fmt.Fprintf(&b, `<col min="%d" max="%d" width="%d" customWidth="1"/>`, i+1, i+1, w)
	}
	b.WriteString("</cols><sheetData>")
	for i, row := range s.rows {
		fmt.Fprintf(&b, `<row r="%d">`, i+1)
		for j, value := range row {
			if value == nil || value == "" {
				continue
			}
			style := 0
			switch {
			case i == 0:
				style = 1
			case slices.Contains(s.wrap, j+1):
				style = 2
			case value == "OSS":
				style = 3
			case value == "Enterprise":
				style = 4
			case strings.HasPrefix(fmt.Sprint(value), "Cloud"):
				style = 5
			}
			fmt.Fprintf(&b, `<c r="%s%d" s="%d"`, col(j+1), i+1, style)
			if n, ok := value.(int); ok {
				fmt.Fprintf(&b, "><v>%d</v></c>", n)
			} else {
				b.WriteString(` t="inlineStr"><is><t xml:space="preserve">`)
				b.WriteString(escaped.Replace(fmt.Sprint(value)))
				b.WriteString("</t></is></c>")
			}
		}
		b.WriteString("</row>")
	}
	b.WriteString("</sheetData>")
	if len(s.rows) > 0 {
		fmt.Fprintf(&b, `<autoFilter ref="A1:%s%d"/>`, col(len(s.rows[0])), len(s.rows))
	}
	b.WriteString("</worksheet>")
	return b.String()
}

func writeWorkbook(out string, sheets []sheet) (err error) {
	dir := filepath.Dir(out)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".feature-table-*.xlsx")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(file.Name()))
		}
	}()
	z := zip.NewWriter(file)
	put := func(name, content string) error {
		w, err := z.Create(name)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, content)
		return err
	}
	var types, book, relations strings.Builder
	fmt.Fprint(&types, xmlIntro, `<Types xmlns="`, schema, `package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	fmt.Fprint(&book, xmlIntro, `<workbook xmlns="`, spreadsheet, `" xmlns:r="`, rels, `"><sheets>`)
	fmt.Fprint(&relations, xmlIntro, `<Relationships xmlns="`, packageRels, `">`)
	for i, s := range sheets {
		n := i + 1
		fmt.Fprintf(&types, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, n)
		fmt.Fprintf(&book, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, escaped.Replace(s.name), n, n)
		fmt.Fprintf(&relations, `<Relationship Id="rId%d" Type="%s/worksheet" Target="worksheets/sheet%d.xml"/>`, n, rels, n)
	}
	types.WriteString("</Types>")
	book.WriteString("</sheets></workbook>")
	fmt.Fprintf(&relations, `<Relationship Id="rId%d" Type="%s/styles" Target="styles.xml"/></Relationships>`, len(sheets)+1, rels)
	meta := [][2]string{{"[Content_Types].xml", types.String()}, {"_rels/.rels", xmlIntro + `<Relationships xmlns="` + packageRels + `"><Relationship Id="rId1" Type="` + rels + `/officeDocument" Target="xl/workbook.xml"/></Relationships>`}, {"xl/workbook.xml", book.String()}, {"xl/_rels/workbook.xml.rels", relations.String()}, {"xl/styles.xml", styles}}
	for _, m := range meta {
		if err = put(m[0], m[1]); err != nil {
			break
		}
	}
	for i, s := range sheets {
		if err != nil {
			break
		}
		err = put(fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), s.xml())
	}
	if err = errors.Join(err, z.Close(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), out)
}
