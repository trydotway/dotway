package tools

import (
	"regexp"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"dotway.dev/agent/internal/computer"
)

// The loop asks its owner before a step that sends, buys, deletes or moves
// something. The model says when that is so, but it can forget, or be talked
// out of it by a page. So the computer also reads the label of what the step
// would press. Either one is enough to ask.

// loopQuestion is what the owner is asked. Model holds the words of the model,
// everything else was read from the screen by this computer.
type loopQuestion struct {
	Model   string
	Command string
	Control string
	Window  string
	Why     string
}

func (q loopQuestion) String() string {
	parts := []string{}
	if q.Model != "" {
		parts = append(parts, "The model says: "+q.Model)
	}
	what := q.Command
	if q.Control != "" {
		what += " on " + q.Control
	}
	if q.Window != "" {
		what += " in " + q.Window
	}
	parts = append(parts, "The step: "+what)
	if q.Why != "" {
		parts = append(parts, q.Why)
	}
	return strings.Join(parts, ". ") + ". Nothing was sent yet. Go on?"
}

// loopVerbs count anywhere in a short label. English and Vietnamese, because
// these are the languages of the owners.
var loopVerbs = words(`send|submit|delete|erase|buy|purchase|pay|publish|checkout|check out|place (?:your |the )?order|order now|donate|wire|uninstall|unsubscribe|empty trash|cancel (?:my |your |the )?(?:order|subscription)|transfer (?:money|funds)|gửi|xóa|xoá|mua|nộp|thanh toán|đặt (?:hàng|mua|vé|phòng|bàn)|chuyển (?:tiền|khoản)|nạp tiền|rút tiền|gỡ cài đặt|(?:hủy|huỷ) (?:đơn|đăng ký|đặt)`)

// loopFirstVerbs count only as the first word of a label.
var loopFirstVerbs = words(`agree|i agree|accept|i accept|remove|move|transfer|post|repost|tweet|order|subscribe|book|reserve|discard|trash|invite|approve|sign|merge|deploy|withdraw|di chuyển|chuyển|đăng|gỡ|mời|chấp nhận|tôi đồng ý|duyệt|phê duyệt|ký|xác nhận (?:đơn|mua|thanh toán|chuyển)`)

// loopLateVerbs open a form when nothing was typed yet and send it afterwards.
var loopLateVerbs = words(`reply|comment|share|confirm|save and send|ok|yes|trả lời|bình luận|chia sẻ|xác nhận|đồng ý`)

// loopHarmless labels only look like the ones above.
var loopHarmless = words(`đăng (?:nhập|xuất)|sign (?:in|out)|order (?:history|by)|move (?:up|down|left|right)|undo send|hoàn tác`)

func words(list string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[^\pL\pN])(?:` + list + `)(?:$|[^\pL\pN])`)
}

// loopSearch names fields where Return only looks something up.
var loopSearch = words(`search|find|filter|address and search bar|address|url|tìm|tìm kiếm|lọc|địa chỉ và tìm kiếm|thanh địa chỉ`)

const loopLabelRunes = 60 // longer is a paragraph or a row of a list

func loopLabel(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFC.String(name))), " ")
}

// loopLabelRisk tells whether pressing something with this label may send,
// buy, delete or move something.
func loopLabelRisk(role, name string, typed bool) string {
	label := loopLabel(name)
	if label == "" || len([]rune(label)) > loopLabelRunes || loopHarmless.MatchString(label) {
		return ""
	}
	first := func(verbs *regexp.Regexp) bool {
		at := verbs.FindStringIndex(label)
		return at != nil && at[0] == 0
	}
	hit := false
	switch role {
	case "button", "menu_item", "image":
		hit = loopVerbs.MatchString(label) || first(loopFirstVerbs) || typed && first(loopLateVerbs)
	case "link", "list_item", "custom", "text", "pane", "check_box", "radio_button":
		// "How to send money" is something to read.
		hit = len(strings.Fields(label)) <= 4 && (first(loopVerbs) || first(loopFirstVerbs) || typed && first(loopLateVerbs))
	}
	if !hit {
		return ""
	}
	return "Its label says that it may send, buy, delete, move or agree to something"
}

// loopClickRisk is about the control under a click.
func loopClickRisk(c computer.Control, typed bool) string {
	if why := loopLabelRisk(c.Role, c.Name, typed); why != "" {
		return why
	}
	if typed && c.ID == "" {
		return "This computer could not read what the click would press, and text was typed before"
	}
	if typed && strings.TrimSpace(c.Name) == "" && (c.Role == "button" || c.Role == "image" || c.Role == "link") {
		return "It has no label, and it may send what was typed before"
	}
	return ""
}

// loopKeyRisk is about a key and the control that would get it.
func loopKeyRisk(chord computer.KeyChord, c computer.Control, known, typed bool) string {
	field := c.Role == "edit" || c.Role == "combo_box" || c.Role == "document"
	switch chord.Key {
	case "enter":
		if chord.Mods&(computer.ModCtrl|computer.ModMeta) != 0 {
			return "Many programs send with this key"
		}
		if chord.Mods != 0 {
			return ""
		}
		if known && !field {
			if why := loopLabelRisk(c.Role, c.Name, typed); why != "" {
				return why
			}
			if slices.Contains([]string{"data_item", "data_grid", "table", "list_item", "menu_item", "tab_item", "link", "button"}, c.Role) {
				return ""
			}
		}
		if typed && !(known && loopSearch.MatchString(loopLabel(c.Name))) {
			return "Return after typing may send the text"
		}
	case "space":
		if known && !field {
			return loopLabelRisk(c.Role, c.Name, typed)
		}
	case "delete":
		if !known || !field {
			return "It may delete what is selected"
		}
	case "backspace":
		if chord.Mods&computer.ModMeta != 0 && !(known && field) {
			return "It may delete what is selected"
		}
	}
	return ""
}

// loopEditors get a plain Return for a new line. Everywhere else it could send
// the text before the rest is there, so the loop adds Shift.
var loopEditors = []string{"notepad.exe", "notepad++.exe", "wordpad.exe", "winword.exe", "soffice.bin", "soffice.exe", "onenote.exe", "code.exe", "devenv.exe"}

var loopShells = []string{"windowsterminal.exe", "cmd.exe", "powershell.exe", "pwsh.exe", "conhost.exe", "openconsole.exe", "mintty.exe", "putty.exe", "wsl.exe"}
