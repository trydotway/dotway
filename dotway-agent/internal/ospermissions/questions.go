package ospermissions

import "dotway.dev/agent/internal/computer"

const (
	optionOpen    = "open"
	optionSkip    = "skip"
	optionRestart = "restart"
)

type words struct{ vi, en string }

func (w words) in(vietnamese bool) string {
	if vietnamese {
		return w.vi
	}
	return w.en
}

var (
	guideTitle = words{"Thiết lập quyền", "Set up permissions"}

	firstQuestions = map[computer.SystemPermission]words{
		computer.PermissionScreenRecording: {"Cho phép Dotway xem màn hình?", "Let Dotway see the screen?"},
		computer.PermissionAccessibility:   {"Cho phép Dotway dùng chuột và bàn phím?", "Let Dotway use the mouse and keyboard?"},
	}
	// After the person opened System Settings the badge names what to turn on
	// there, and stays until macOS confirms it. macOS files Screen Recording
	// under the App around the Agent, and Accessibility under the Agent itself.
	openedQuestions = map[computer.SystemPermission]words{
		computer.PermissionScreenRecording: {"Bật Dotway trong mục Ghi màn hình", "Turn on Dotway under Screen Recording"},
		computer.PermissionAccessibility:   {"Trợ năng: bật Dotway Agent cho mọi ứng dụng", "Accessibility: allow Dotway Agent for all apps"},
	}
	// The page that controls other apps got a new name and other steps in macOS
	// 27. The badge leaves the name out: that page is the one in front.
	newerQuestions = map[computer.ControlSetting]words{
		computer.SettingDeviceControl:      {"Bật Dotway Agent để điều khiển mọi ứng dụng", "Allow Dotway Agent to control all apps"},
		computer.SettingProtectionOverride: {"+ Dotway Agent: chọn vài hoặc tất cả ứng dụng", "Add Dotway Agent (+). Choose some or all apps."},
	}
	questionIcons = map[computer.SystemPermission]string{
		computer.PermissionScreenRecording: "device-desktop",
		computer.PermissionAccessibility:   "shield-check",
	}

	openLabel      = words{"Mở cài đặt quyền", "Open settings"}
	openAgainLabel = words{"Mở lại cài đặt quyền", "Open settings again"}
	skipLabel      = words{"Bỏ qua", "Skip"}

	restartQuestion = words{"Khởi động lại Agent để dùng quyền mới?", "Restart the Agent to use the new permission?"}
	restartLabel    = words{"Khởi động lại Agent", "Restart the Agent"}
	laterLabel      = words{"Để sau", "Later"}
)

func permissionPrompt(id computer.SystemPermission, setting computer.ControlSetting, opened, vietnamese bool) computer.BadgePrompt {
	question, label, icon := firstQuestions[id], openLabel, "settings"
	if opened {
		question, label, icon = openedQuestions[id], openAgainLabel, "refresh"
		if newer, ok := newerQuestions[setting]; ok && id == computer.PermissionAccessibility {
			question = newer
		}
	}
	return computer.BadgePrompt{Question: question.in(vietnamese), Icon: questionIcons[id], Options: []computer.PromptOption{
		{ID: optionOpen, Label: label.in(vietnamese), Icon: icon},
		{ID: optionSkip, Label: skipLabel.in(vietnamese), Icon: "clock"},
	}}
}

func restartPrompt(vietnamese bool) computer.BadgePrompt {
	return computer.BadgePrompt{Question: restartQuestion.in(vietnamese), Icon: "refresh", Options: []computer.PromptOption{
		{ID: optionRestart, Label: restartLabel.in(vietnamese), Icon: "refresh"},
		{ID: optionSkip, Label: laterLabel.in(vietnamese), Icon: "clock"},
	}}
}
