package main

import (
	"fmt"
	"os"
	"strings"
)

// The CLI speaks English and Vietnamese, like the App. Commands, file paths,
// device names and errors from the Agent or the operating system stay as is.
var vietnamese = map[string]string{
	"Your computer, ready for AI agents": "Máy của bạn, sẵn sàng cho AI agent",

	"Connected":         "Đã kết nối",
	"Connecting":        "Đang kết nối",
	"Reconnecting":      "Đang kết nối lại",
	"Off":               "Đang tắt",
	"Offline":           "Ngoại tuyến",
	"Not connected yet": "Chưa kết nối",
	"Sign in again":     "Cần đăng nhập lại",

	"Paused by your plan": "Tạm ngưng do gói hiện tại",
	"Your plan does not cover this computer now. Free covers one computer.": "Gói hiện tại chưa bao gồm máy này. Gói Free dùng cho một máy.",
	"To use it again, upgrade if needed and press Restore here: %s":         "Để dùng lại, nâng cấp nếu cần rồi bấm Khôi phục tại đây: %s",
	"Dotway keeps running and connects by itself after that.":               "Dotway vẫn chạy và sẽ tự kết nối lại sau đó.",

	"Computer":   "Máy",
	"Gateway":    "Gateway",
	"Background": "Chạy nền",
	"Version":    "Phiên bản",
	"Managed by": "Quản lý bởi",

	"running, starts when you sign in": "đang chạy, tự bật khi đăng nhập máy",
	"running":                          "đang chạy",
	"stopped":                          "đã dừng",
	"you decide in the Portal after connecting": "bạn quyết định trong Portal sau khi kết nối",
	"not set up": "chưa thiết lập",
	"This command runs apart from the Agent, which may stop meanwhile. Later: dotway status": "Lệnh này chạy tách khỏi Agent, vì Agent có thể dừng giữa chừng. Xem lại bằng: dotway status",
	"Dotway runs in a terminal and ends with it":                                             "Dotway đang chạy trong một cửa sổ lệnh và dừng cùng cửa sổ đó",
	"on":                                     "bật",
	"off":                                    "tắt",
	"the Dotway App or another installation": "app Dotway hoặc một bản cài khác",
	"%s is installed, run %s to switch to it": "đã có bản %s, chạy %s để chuyển sang",

	"Connect this computer now?":               "Kết nối máy này ngay?",
	"Nothing was changed.":                     "Chưa thay đổi gì.",
	"Next":                                     "Tiếp theo",
	"connect this computer":                    "kết nối máy này",
	"turn Dotway on":                           "bật Dotway",
	"find out what is wrong":                   "tìm nguyên nhân lỗi",
	"every command":                            "xem mọi lệnh",
	"let AI agents see and control the screen": "cho AI agent xem và điều khiển màn hình",

	"Preparing Dotway…":                        "Đang chuẩn bị Dotway…",
	"Dotway could not be prepared":             "Không chuẩn bị được Dotway",
	"Signing in…":                              "Đang đăng nhập…",
	"Approve this computer in your browser":    "Duyệt máy này trong trình duyệt",
	"Open this link on your phone or computer": "Mở liên kết này trên điện thoại hoặc máy tính của bạn",
	"Downloading Dotway %s…":                   "Đang tải Dotway %s…",
	"The dotway command is version %s again.":  "Lệnh dotway đã trở lại bản %s.",
	"Dotway %s could not be installed: %s":     "Chưa cài được Dotway %s: %s",
	"Downloading a browser…":                   "Đang tải trình duyệt…",
	"Downloading a browser… %d%%":              "Đang tải trình duyệt… %d%%",
	"Waiting for your approval…":               "Đang chờ bạn duyệt…",
	"Approved":                                 "Đã duyệt",
	"Sign-in did not finish":                   "Chưa đăng nhập xong",
	"Setting up the background Agent…":         "Đang thiết lập Agent chạy nền…",
	"The background Agent could not be set up": "Không thiết lập được Agent chạy nền",
	"Starting…":                                "Đang khởi động…",
	"The background Agent did not start":       "Agent chạy nền không khởi động",
	"Stopping…":                                "Đang dừng…",
	"The background Agent did not stop":        "Agent chạy nền không dừng",
	"Connecting…":                              "Đang kết nối…",
	"Not connected to %s":                      "Chưa kết nối được tới %s",
	"Putting the previous version back…":       "Đang đưa bản trước trở lại…",
	"The previous version is running again":    "Bản trước đã chạy lại",
	"The previous version did not start":       "Bản trước không khởi động được",

	"Updated from %s to %s": "Đã nâng cấp từ %s lên %s",
	"Dotway runs in the background. You can close this window.": "Dotway chạy nền. Bạn có thể đóng cửa sổ này.",
	"Dotway App %s":                       "App Dotway %s",
	"Dotway App %s is the newest version": "App Dotway %s là bản mới nhất",
	"Dotway App %s is available, you have %s. Downloading it…": "Đã có app Dotway %s, bạn đang dùng %s. Đang tải về…",
	"Dotway is off. It stays off until you run %s.":            "Dotway đã tắt và sẽ tắt cho đến khi bạn chạy %s.",
	"Dotway is not set up on this computer.":                   "Máy này chưa thiết lập Dotway.",

	"This server stops Dotway when you sign out.": "Máy chủ này sẽ dừng Dotway khi bạn đăng xuất.",
	"To keep it running: %s":                      "Để giữ Dotway chạy: %s",

	"This removes the sign-in of this computer. You approve it again the next time you connect.": "Lệnh này xóa đăng nhập của máy. Lần kết nối sau bạn phải duyệt lại.",
	"Sign this computer out?": "Đăng xuất máy này?",
	"Signed out":              "Đã đăng xuất",

	"Turn Computer Use on in the Portal, under Settings.": "Bật Computer Use trong Portal, mục Cài đặt.",
	"Waiting for the Portal…":                             "Đang chờ Portal…",
	"Computer Use is on":                                  "Computer Use đã bật",
	"Computer Use is off":                                 "Computer Use đã tắt",
	"Computer Use is still off":                           "Computer Use vẫn tắt",

	"This removes the background Agent from this computer.": "Lệnh này gỡ Agent chạy nền khỏi máy.",
	"Remove Dotway?":                         "Gỡ Dotway?",
	"The background Agent was removed":       "Đã gỡ Agent chạy nền",
	"The sign-in of this computer was kept.": "Đăng nhập của máy vẫn được giữ.",
	"The Dotway App still runs the background Agent, so it was left alone.": "App Dotway vẫn đang chạy Agent nền nên Agent đó được giữ nguyên.",
	"To remove the command itself: %s":                                      "Để gỡ luôn lệnh này: %s",

	"Dotway %s is the newest version":     "Dotway %s là bản mới nhất",
	"Dotway %s is available, you have %s": "Đã có Dotway %s, bạn đang dùng %s",
	"To install it: %s":                   "Để cài: %s",

	"Online updates are off on this computer":                                                                                      "Cập nhật online đang tắt trên máy này",
	"Dotway does not install the Agent of this computer itself. Update it where it came from.":                                     "Dotway không tự cài Agent của máy này. Hãy cập nhật ở nơi bạn đã cài nó.",
	"The background Agent did not take the update: another one may be running, or it is not connected. See dotway status.":         "Agent nền chưa nhận bản cập nhật: có thể đang cập nhật bản khác, hoặc Agent chưa kết nối. Xem dotway status.",
	"There is no update with this id":                                                                                              "Không có bản cập nhật nào với mã này",
	"The Agent restarts within about a minute and connects again by itself. Do not run this command again. To see how it went: %s": "Agent khởi động lại trong khoảng một phút rồi tự kết nối lại. Không chạy lại lệnh này. Để xem kết quả: %s",
	"The update to %s did not connect. Dotway %s works again.":                                                                     "Bản %s không kết nối được. Dotway %s đã chạy lại.",
	"The update to %s did not work (%s). Dotway %s is unchanged.":                                                                  "Chưa cập nhật được lên %s (%s). Dotway %s vẫn giữ nguyên.",
	"The update from %s to %s is on its way.":                                                                                      "Đang cập nhật từ %s lên %s.",

	"Everything works":                        "Mọi thứ hoạt động",
	"%d of %d checks need attention":          "%d trong %d mục cần xử lý",
	"Saved a report without private data: %s": "Đã lưu báo cáo, không có dữ liệu riêng tư: %s",
	"Settings file":                           "Tệp cài đặt",
	"Sign-in":                                 "Đăng nhập",
	"Gateway reachable":                       "Gọi được Gateway",
	"Starts by itself":                        "Tự khởi động",
	"Connection":                              "Kết nối",
	"Stays on after sign-out":                 "Vẫn chạy sau khi đăng xuất",

	"Something went wrong": "Có lỗi xảy ra",
	"Try %s":               "Thử %s",
	"Another Dotway command is still running. Try again in a moment.": "Một lệnh Dotway khác đang chạy. Hãy thử lại sau giây lát.",
	"Stopped. Run %s to continue.":                                    "Đã dừng. Chạy %s để tiếp tục.",
	"This session cannot run a background Agent. Sign in to this computer directly or over SSH, or keep Dotway in this window with %s.": "Phiên này không chạy được Agent nền. Hãy đăng nhập trực tiếp hoặc qua SSH, hoặc giữ Dotway trong cửa sổ này bằng %s.",
	"The previous version keeps running, so nothing is lost.":                                                                           "Bản trước vẫn chạy nên không mất gì.",
	"dotway up always runs in the background. To stay in this window, use dotway run.":                                                  "dotway up luôn chạy nền. Để chạy trong cửa sổ này, dùng dotway run.",
	"AI agents can also control the screen. To block that: %s":                                                                          "AI cũng điều khiển được màn hình. Để chặn: %s",
	"Unknown command: %s": "Không có lệnh: %s",
}

var cliLanguage = detectLanguage(os.Getenv, systemLanguage)

func detectLanguage(getenv func(string) string, system func() string) string {
	for _, key := range []string{"DOTWAY_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		value := strings.ToLower(strings.TrimSpace(getenv(key)))
		if value == "" || value == "c" || value == "posix" || strings.HasPrefix(value, "c.") {
			continue
		}
		return languageOf(value)
	}
	return languageOf(strings.ToLower(system()))
}

func languageOf(locale string) string {
	if locale == "vi" || strings.HasPrefix(locale, "vi_") || strings.HasPrefix(locale, "vi-") || strings.HasPrefix(locale, "vi.") {
		return "vi"
	}
	return "en"
}

// tr translates one fixed sentence; untranslated text stays English.
func tr(text string) string {
	if cliLanguage == "vi" {
		if translated, ok := vietnamese[text]; ok {
			return translated
		}
	}
	return text
}

func trf(format string, values ...any) string { return fmt.Sprintf(tr(format), values...) }
