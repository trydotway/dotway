package document

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
)

// excelUnzipSizeLimit bounds the total unzipped size of an opened workbook
// (T066). excelize's default is about 16 GB of temporary data; this matches
// the PDF staging and DOCX decompression limits. A variable so tests can lower it.
var excelUnzipSizeLimit int64 = 256 << 20

func excelOpenOptions() excelize.Options {
	xmlLimit := int64(excelize.StreamChunkSize) // excelize's in-memory XML default (16 MiB)
	if xmlLimit > excelUnzipSizeLimit {
		xmlLimit = excelUnzipSizeLimit
	}
	return excelize.Options{UnzipSizeLimit: excelUnzipSizeLimit, UnzipXMLSizeLimit: xmlLimit}
}

const excelModifyHint = "[To MODIFY cells: use edit_block with range param, e.g., edit_block(path, {range: \"Sheet1!E5\", content: [[newValue]]}). read_file accepts the same range form, or pass sheet + range separately.]"

func WriteExcel(path, content, mode string) error {
	return saveExcelAtomic(path, func(w io.Writer) error {
		var previous *os.File
		if mode == "append" {
			var err error
			previous, err = os.Open(path)
			if err != nil {
				return err
			}
			defer previous.Close()
		}
		return WriteExcelTo(w, previous, filepath.Ext(path), content, mode)
	})
}

func WriteExcelTo(out io.Writer, previous io.Reader, extension, content, mode string) error {
	var payload any
	dec := json.NewDecoder(strings.NewReader(content))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		return fmt.Errorf("invalid Excel JSON content: %w", err)
	}

	if mode == "append" {
		f, err := excelize.OpenReader(previous, excelOpenOptions())
		if err != nil {
			return err
		}
		defer f.Close()
		f.Path = "workbook" + extension
		rows, ok := normalizeRows(payload)
		if !ok {
			return errors.New("append mode requires a JSON 2D array")
		}
		sheets := f.GetSheetList()
		if len(sheets) == 0 {
			return errors.New("workbook has no sheets")
		}
		existing, _ := f.GetRows(sheets[0])
		startRow := len(existing) + 1
		for r, row := range rows {
			for c, value := range row {
				cell, _ := excelize.CoordinatesToCellName(c+1, startRow+r)
				if err := f.SetCellValue(sheets[0], cell, normalizeJSONValue(value)); err != nil {
					return err
				}
			}
		}
		return f.Write(out)
	}

	f := excelize.NewFile()
	defer f.Close()
	defaultSheet := f.GetSheetName(0)

	switch v := payload.(type) {
	case []any:
		rows, ok := normalizeRows(v)
		if !ok {
			return errors.New("Excel content must be a JSON 2D array")
		}
		if err := writeSheetRows(f, defaultSheet, rows); err != nil {
			return err
		}
	case map[string]any:
		sheetNames := make([]string, 0, len(v))
		for sheetName := range v {
			sheetNames = append(sheetNames, sheetName)
		}
		sort.Strings(sheetNames)
		first := true
		for _, sheetName := range sheetNames {
			raw := v[sheetName]
			rows, ok := normalizeRows(raw)
			if !ok {
				return fmt.Errorf("sheet %q must contain a JSON 2D array", sheetName)
			}
			name := strings.TrimSpace(sheetName)
			if name == "" {
				return errors.New("sheet name cannot be empty")
			}
			if first {
				if err := f.SetSheetName(defaultSheet, name); err != nil {
					return err
				}
				first = false
			} else {
				if _, err := f.NewSheet(name); err != nil {
					return err
				}
			}
			if err := writeSheetRows(f, name, rows); err != nil {
				return err
			}
		}
	default:
		return errors.New("Excel content must be a JSON 2D array or object of sheet arrays")
	}

	// Excelize uses this suffix to choose the workbook content type.
	f.Path = "workbook" + extension
	return f.Write(out)
}

func normalizeRows(v any) ([][]any, bool) {
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	rows := make([][]any, 0, len(raw))
	for _, item := range raw {
		row, ok := item.([]any)
		if !ok {
			return nil, false
		}
		rows = append(rows, row)
	}
	return rows, true
}

func writeSheetRows(f *excelize.File, sheet string, rows [][]any) error {
	for r, row := range rows {
		for c, value := range row {
			cell, _ := excelize.CoordinatesToCellName(c+1, r+1)
			if err := f.SetCellValue(sheet, cell, normalizeJSONValue(value)); err != nil {
				return err
			}
		}
	}
	return nil
}

func normalizeJSONValue(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(string(x), 64); err == nil {
			return f
		}
		return string(x)
	default:
		return v
	}
}

func ReadExcel(path, sheet, cellRange string, offset, length int) (string, error) {
	input, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer input.Close()
	return ReadExcelFrom(input, path, sheet, cellRange, offset, length)
}

func ReadExcelFrom(input io.Reader, path, sheet, cellRange string, offset, length int) (string, error) {
	f, err := excelize.OpenReader(input, excelOpenOptions())
	if err != nil {
		return "", err
	}
	defer f.Close()

	sheet, cellRange, err = resolveSheetAndRange(f, sheet, cellRange)
	if err != nil {
		return "", err
	}

	var rows [][]any
	if cellRange != "" {
		startCol, startRow, endCol, endRow, err := rangeToCoordinates(cellRange)
		if err != nil {
			return "", err
		}
		for r := startRow; r <= endRow; r++ {
			row := make([]any, 0, endCol-startCol+1)
			for c := startCol; c <= endCol; c++ {
				cell, _ := excelize.CoordinatesToCellName(c, r)
				value, err := typedCellValue(f, sheet, cell)
				if err != nil {
					return "", err
				}
				row = append(row, value)
			}
			rows = append(rows, row)
		}
	} else {
		rows, err = readExcelRows(f, sheet, offset, length)
		if err != nil {
			return "", err
		}
	}

	raw, err := json.Marshal(rows)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("[Sheet: '%s' from %s]\n%s\n\n%s", sheet, path, excelModifyHint, string(raw)), nil
}

func resolveSheetAndRange(f *excelize.File, sheet, cellRange string) (string, string, error) {
	if strings.Contains(cellRange, "!") {
		parts := strings.SplitN(cellRange, "!", 2)
		if sheet == "" {
			sheet = parts[0]
		}
		cellRange = parts[1]
	}
	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return "", "", errors.New("workbook has no sheets")
	}
	if sheet == "" {
		sheet = sheets[0]
	} else if idx, err := strconv.Atoi(sheet); err == nil {
		if idx < 0 || idx >= len(sheets) {
			return "", "", errors.New("sheet index out of range")
		}
		sheet = sheets[idx]
	}
	found := false
	for _, s := range sheets {
		if s == sheet {
			found = true
			break
		}
	}
	if !found {
		return "", "", fmt.Errorf("sheet %q not found", sheet)
	}
	return sheet, cellRange, nil
}

func typedCellValue(f *excelize.File, sheet, cell string) (any, error) {
	t, err := f.GetCellType(sheet, cell)
	if err != nil {
		return nil, err
	}
	raw, err := f.GetCellValue(sheet, cell, excelize.Options{RawCellValue: true})
	if err != nil {
		return nil, err
	}
	if raw == "" {
		return "", nil
	}
	switch t {
	case excelize.CellTypeBool:
		v, err := strconv.ParseBool(raw)
		if err == nil {
			return v, nil
		}
	case excelize.CellTypeNumber, excelize.CellTypeUnset:
		if i, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return i, nil
		}
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f, nil
		}
	}
	value, err := f.GetCellValue(sheet, cell)
	if err != nil {
		return nil, err
	}
	return value, nil
}

func EditExcelRange(path, rangeSpec string, content any) error {
	return saveExcelAtomic(path, func(w io.Writer) error {
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		defer input.Close()
		return EditExcelRangeTo(w, input, filepath.Ext(path), rangeSpec, content)
	})
}

func EditExcelRangeTo(out io.Writer, input io.Reader, extension, rangeSpec string, content any) error {
	if strings.TrimSpace(rangeSpec) == "" {
		return errors.New("range is required for Excel edit_block")
	}
	f, err := excelize.OpenReader(input, excelOpenOptions())
	if err != nil {
		return err
	}
	defer f.Close()
	f.Path = "workbook" + extension

	sheet := ""
	cellRange := rangeSpec
	if strings.Contains(rangeSpec, "!") {
		parts := strings.SplitN(rangeSpec, "!", 2)
		sheet, cellRange = parts[0], parts[1]
	}
	sheet, cellRange, err = resolveSheetAndRange(f, sheet, cellRange)
	if err != nil {
		return err
	}

	startCol, startRow, endCol, endRow, err := rangeToCoordinates(cellRange)
	if err != nil {
		return err
	}
	rows, ok := normalizeRows(content)
	if !ok {
		return errors.New("Excel edit content must be a 2D array")
	}
	if len(rows) > endRow-startRow+1 {
		return errors.New("Excel edit content has more rows than target range")
	}
	for r, row := range rows {
		if len(row) > endCol-startCol+1 {
			return errors.New("Excel edit content has more columns than target range")
		}
		for c, value := range row {
			cell, _ := excelize.CoordinatesToCellName(startCol+c, startRow+r)
			if err := f.SetCellValue(sheet, cell, normalizeJSONValue(value)); err != nil {
				return err
			}
		}
	}
	return f.Write(out)
}

func readExcelRows(f *excelize.File, sheet string, offset, length int) ([][]any, error) {
	if length <= 0 {
		length = 1000
	}
	if offset < 0 {
		rawRows, err := f.GetRows(sheet)
		if err != nil {
			return nil, err
		}
		offset = len(rawRows) + offset
		if offset < 0 {
			offset = 0
		}
	}
	rows, err := f.Rows(sheet)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([][]any, 0, length)
	rowIndex := 0
	for rows.Next() {
		if rowIndex < offset {
			rowIndex++
			continue
		}
		if len(result) >= length {
			break
		}
		rawRow, err := rows.Columns()
		if err != nil {
			return nil, err
		}
		row := make([]any, 0, len(rawRow))
		for column := 1; column <= len(rawRow); column++ {
			cell, _ := excelize.CoordinatesToCellName(column, rowIndex+1)
			value, err := typedCellValue(f, sheet, cell)
			if err != nil {
				return nil, err
			}
			row = append(row, value)
		}
		result = append(result, row)
		rowIndex++
	}
	if err := rows.Error(); err != nil {
		return nil, err
	}
	return result, nil
}

func saveExcelAtomic(path string, write func(io.Writer) error) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		if err != nil {
			_ = os.Remove(tmpPath)
		}
	}()
	if err = write(tmp); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if info, statErr := os.Stat(path); statErr == nil {
		if chmodErr := os.Chmod(tmpPath, info.Mode().Perm()); chmodErr != nil {
			return chmodErr
		}
	}
	if err = os.Rename(tmpPath, path); err != nil {
		return err
	}
	return nil
}

func rangeToCoordinates(r string) (int, int, int, int, error) {
	parts := strings.SplitN(strings.TrimSpace(r), ":", 2)
	start := parts[0]
	end := start
	if len(parts) == 2 {
		end = parts[1]
	}
	sc, sr, err := excelize.CellNameToCoordinates(start)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	ec, er, err := excelize.CellNameToCoordinates(end)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if ec < sc {
		sc, ec = ec, sc
	}
	if er < sr {
		sr, er = er, sr
	}
	return sc, sr, ec, er, nil
}
