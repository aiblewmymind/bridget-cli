// Package service registers the background app (`bridget agent run`) with the operating
// system, per user and without admin rights: a LaunchAgent on macOS, a Scheduled Task at logon
// on Windows, a systemd user service on Linux.
//
// Restart contract (Global Constraints): exit 0 means "stay stopped", exit 75 means "start me
// again".
//   - macOS: launchd KeepAlive {SuccessfulExit: false} restarts on a non-zero exit only.
//   - Linux: systemd Restart=on-failure restarts on a non-zero exit only.
//   - Windows: Task Scheduler's RestartOnFailure does not fire on a non-zero exit
//     code, so the logon trigger repeats every minute, indefinitely, with
//     MultipleInstancesPolicy IgnoreNew: a running agent is never doubled, and an agent that
//     crashed or exited 75 is started again within a minute. That repetition would also restart
//     an agent that exited 0, so every exit-0 path ("stay stopped": 401, claim_held) must call
//     Uninstall first, which deletes the task.
package service

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// Label is the macOS identity (LaunchAgent label, signing identifier); it never changes.
const Label = "com.aiblewmymind.bridget"

// TaskName is the Windows Scheduled Task; UnitName the systemd user unit.
const (
	TaskName = "Bridget"
	UnitName = "bridget"
)

// Manager is the OS registration. Default is this OS's; commands use it through the package
// functions so tests can swap it.
type Manager interface {
	// Install writes the definition for exe and starts it now. It is idempotent.
	Install(exe string) error
	// Uninstall stops and removes the definition. Idempotent: nothing installed is fine.
	Uninstall() error
	// Status reports whether a definition is installed and whether the app is running.
	Status() (installed, running bool, err error)
	// Supported reports whether this computer can run the background app, and if not, why
	// (in words for the user).
	Supported() (bool, string)
	// Restart stops the running app so the OS starts it again from the binary on disk (after
	// `bridget update`): launchctl kickstart -k on macOS, systemctl --user restart on Linux,
	// schtasks /End on Windows, where the task's one-minute repetition starts it again (no /Run)
	//. Stopping it mid-pass has the same exposure as a crash, which a pass already
	// survives.
	Restart() error
}

// Default is this operating system's Manager.
var Default Manager = osManager{}

func Install(exe string) error                     { return Default.Install(exe) }
func Uninstall() error                             { return Default.Uninstall() }
func Status() (installed, running bool, err error) { return Default.Status() }
func Supported() (bool, string)                    { return Default.Supported() }
func Restart() error                               { return Default.Restart() }

// Run executes an OS tool (launchctl, schtasks, systemctl, powershell) and returns its combined
// output. Tests replace it, so no test ever touches the real service manager.
var Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	return osexec.CommandContext(ctx, name, args...).CombinedOutput()
}

// Sleep waits between retries (tests replace it).
var Sleep = func(d time.Duration) { time.Sleep(d) }

// runTimeout bounds every OS tool call.
const runTimeout = 30 * time.Second

func run(name string, args ...string) ([]byte, error) {
	return runWithin(runTimeout, name, args...)
}

func runWithin(d time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return Run(ctx, name, args...)
}

// insideAgent is set by `bridget agent run` (MarkInsideAgent): Uninstall is then called from
// inside the very job it removes, so stopping the job stops the caller. Each OS's Uninstall
// then asks for the stop without waiting on it, and the caller exits 0 itself (restart
// contract).
var insideAgent bool

// MarkInsideAgent records that this process is the background app the OS started.
func MarkInsideAgent() { insideAgent = true }

// selfStopWait bounds the stop request the app makes against its own job (macOS): long enough
// to deliver it, short enough that the app exits promptly.
const selfStopWait = 3 * time.Second

// LogDir is where the OS writes the app's standard output and error.
func LogDir() string { return filepath.Join(paths.Root(), "logs") }

// OutputLog receives the app's standard output and error (crashes, panics). The app's own
// rotated log is a separate file, so rotation never fights the service manager's open
// file handle.
func OutputLog() string { return filepath.Join(LogDir(), "agent-output.log") }

// Exe is the path to register: the running binary, symlinks resolved.
func Exe() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p, nil
}

// xmlEscape escapes text for an XML element body.
func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// Plist is the macOS LaunchAgent for exe, writing standard output and error to logPath.
func Plist(exe, logPath string) string {
	e, l := xmlEscape(exe), xmlEscape(logPath)
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + Label + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + e + `</string>
		<string>agent</string>
		<string>run</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ProcessType</key>
	<string>Background</string>
	<key>LowPriorityIO</key>
	<true/>
	<key>StandardOutPath</key>
	<string>` + l + `</string>
	<key>StandardErrorPath</key>
	<string>` + l + `</string>
</dict>
</plist>
`
}

// TaskXML is the Windows Scheduled Task for exe, run as userID (DOMAIN\user) at that user's
// logon, with the user's own rights (no admin). The logon trigger repeats every minute with no
// end, and MultipleInstancesPolicy IgnoreNew skips a repetition while the agent runs, so a
// crashed or exit-75 agent is started again within a minute. Hidden keeps it out
// of the Task Scheduler list by default; the console window the task opens is closed by the
// agent itself. ExecutionTimeLimit
// PT0S: the default (72 hours) would stop a resident app.
func TaskXML(exe, userID string) string {
	e, u := xmlEscape(exe), xmlEscape(userID)
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Bridget background sync: keeps your linked folder in sync with your shared context.</Description>
    <URI>\` + TaskName + `</URI>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Repetition>
        <Interval>PT1M</Interval>
        <StopAtDurationEnd>false</StopAtDurationEnd>
      </Repetition>
      <Enabled>true</Enabled>
      <UserId>` + u + `</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>` + u + `</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>true</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>` + e + `</Command>
      <Arguments>agent run</Arguments>
    </Exec>
  </Actions>
</Task>
`
}

// systemdQuote quotes one ExecStart argument (systemd.syntax: double quotes, backslash escapes;
// "%" is a specifier and is doubled).
func systemdQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "%", "%%")
	return `"` + s + `"`
}

// Unit is the systemd user service for exe, appending standard output and error to logPath.
func Unit(exe, logPath string) string {
	return `[Unit]
Description=Bridget background sync

[Service]
Type=simple
ExecStart=` + systemdQuote(exe) + ` agent run
Restart=on-failure
RestartSec=10
Nice=10
IOSchedulingClass=idle
StandardOutput=append:` + strings.ReplaceAll(logPath, "%", "%%") + `
StandardError=append:` + strings.ReplaceAll(logPath, "%", "%%") + `

[Install]
WantedBy=default.target
`
}

// PlistPath is ~/Library/LaunchAgents/com.aiblewmymind.bridget.plist (macOS).
func PlistPath() string {
	return filepath.Join(paths.Home(), "Library", "LaunchAgents", Label+".plist")
}

// UnitPath is ~/.config/systemd/user/bridget.service (Linux; XDG_CONFIG_HOME honoured).
func UnitPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" || os.Getenv("BRIDGET_USER_HOME") != "" {
		base = filepath.Join(paths.Home(), ".config")
	}
	return filepath.Join(base, "systemd", "user", UnitName+".service")
}

// TaskXMLPath is where the task definition is written for `schtasks /XML` (Windows).
func TaskXMLPath() string { return filepath.Join(paths.Root(), "bridget-task.xml") }
