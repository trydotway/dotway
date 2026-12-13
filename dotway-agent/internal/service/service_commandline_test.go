package service

import "testing"

func TestComposeServiceBinaryPathPreservesServiceArgs(t *testing.T) {
	t.Parallel()
	cfg := Config{
		BinaryPath: `C:\Program Files\Dotway\dotway-agent.exe`,
		StateDir:   `C:\Users\dotway-uat\AppData\Roaming\Dotway`,
		ServerURL:  "https://mcp-uat.trydotway.com",
	}
	escape := func(s string) string { return "<" + s + ">" }
	got := composeServiceBinaryPath(cfg, escape)
	want := "<C:\\Program Files\\Dotway\\dotway-agent.exe> <service-run> <--state-dir> <C:\\Users\\dotway-uat\\AppData\\Roaming\\Dotway> <--server> <https://mcp-uat.trydotway.com>"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
