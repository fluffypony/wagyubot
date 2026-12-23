// Package notify shows a message on the desktop.
package notify

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

var goos = runtime.GOOS // tests change it

// longest is what a message on the desktop can hold.
const longest = 400

// Show shows it. The text may hold anything; it is never run.
func Show(title, text string) error {
	title, text = clip(title), clip(text)
	ctx, done := context.WithTimeout(context.Background(), 20*time.Second)
	defer done()
	cmd := command(ctx, title, text)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("cannot show a message: %w %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func clip(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	if r := []rune(s); len(r) > longest {
		return string(r[:longest-1]) + "…"
	}
	return s
}

// The text never becomes part of a script: it goes in as an argument or as a
// variable of the environment.
func command(ctx context.Context, title, text string) *exec.Cmd {
	switch goos {
	case "darwin":
		return exec.CommandContext(ctx, "osascript",
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run",
			"--", title, text)
	case "windows":
		cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", toast)
		cmd.Env = append(os.Environ(), "WAGYUBOT_TITLE="+title, "WAGYUBOT_TEXT="+text)
		return cmd
	}
	// Some desktops read the body as markup.
	body := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
	return exec.CommandContext(ctx, "notify-send", "--app-name=WagyuBot", "--", title, body)
}

// toast is a PowerShell script for a Windows message. It borrows PowerShell's own
// name in the notification centre, because Windows shows nothing for a name that no
// installed program has.
const toast = `$ErrorActionPreference = 'Stop'
[void][Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime]
$xml = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)
$lines = $xml.GetElementsByTagName('text')
[void]$lines.Item(0).AppendChild($xml.CreateTextNode($env:WAGYUBOT_TITLE))
[void]$lines.Item(1).AppendChild($xml.CreateTextNode($env:WAGYUBOT_TEXT))
$app = '{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe'
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier($app).Show([Windows.UI.Notifications.ToastNotification]::new($xml))`
