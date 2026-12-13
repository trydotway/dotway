package document

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestWriteExcelUsesDeterministicSheetOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ordered.xlsx")
	content := `{"Zulu":[["z"]],"Alpha":[["a"]],"Middle":[["m"]]}`
	if err := WriteExcel(path, content, "rewrite"); err != nil {
		t.Fatal(err)
	}

	workbook, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer workbook.Close()
	got := strings.Join(workbook.GetSheetList(), ",")
	if got != "Alpha,Middle,Zulu" {
		t.Fatalf("sheet order = %q, want Alpha,Middle,Zulu", got)
	}
}

func TestEditExcelRangePreservesFormulaAndStyle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preserve.xlsx")
	workbook := excelize.NewFile()
	sheet := workbook.GetSheetName(0)
	if err := workbook.SetCellValue(sheet, "A1", 10); err != nil {
		t.Fatal(err)
	}
	if err := workbook.SetCellValue(sheet, "A2", 5); err != nil {
		t.Fatal(err)
	}
	if err := workbook.SetCellFormula(sheet, "B1", "=SUM(A1:A2)"); err != nil {
		t.Fatal(err)
	}
	styleID, err := workbook.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true, Color: "FFFFFF"},
		Fill: excelize.Fill{Type: "pattern", Color: []string{"4472C4"}, Pattern: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := workbook.SetCellStyle(sheet, "B1", "B1", styleID); err != nil {
		t.Fatal(err)
	}
	if err := workbook.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	_ = workbook.Close()

	if err := EditExcelRange(path, "Sheet1!A1:A1", []any{[]any{20}}); err != nil {
		t.Fatal(err)
	}

	edited, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer edited.Close()
	value, err := edited.GetCellValue(sheet, "A1", excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatal(err)
	}
	if value != "20" {
		t.Fatalf("A1 = %q, want 20", value)
	}
	formula, err := edited.GetCellFormula(sheet, "B1")
	if err != nil {
		t.Fatal(err)
	}
	if formula != "=SUM(A1:A2)" {
		t.Fatalf("formula = %q", formula)
	}
	gotStyle, err := edited.GetCellStyle(sheet, "B1")
	if err != nil {
		t.Fatal(err)
	}
	if gotStyle != styleID {
		t.Fatalf("style = %d, want %d", gotStyle, styleID)
	}
}

func TestReadExcelPaginationAndRange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.xlsx")
	workbook := excelize.NewFile()
	sheet := workbook.GetSheetName(0)
	for row := 1; row <= 250; row++ {
		cell, _ := excelize.CoordinatesToCellName(1, row)
		if err := workbook.SetCellValue(sheet, cell, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := workbook.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	_ = workbook.Close()

	page, err := ReadExcel(path, "0", "", 150, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(page, "[[151],[152],[153]]") {
		t.Fatalf("unexpected page output: %s", page)
	}

	cellRange, err := ReadExcel(path, "", "Sheet1!A249:A250", 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(cellRange, "[[249],[250]]") {
		t.Fatalf("unexpected range output: %s", cellRange)
	}
}

func TestEditExcelRangeRejectsOversizedPayload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bounds.xlsx")
	if err := WriteExcel(path, `[[1,2],[3,4]]`, "rewrite"); err != nil {
		t.Fatal(err)
	}
	err := EditExcelRange(path, "Sheet1!A1:A1", []any{[]any{1, 2}})
	if err == nil || !strings.Contains(err.Error(), "more columns") {
		t.Fatalf("error = %v", err)
	}
}
