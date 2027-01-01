//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
)

const autoStartTaskName = "MihomoAppRouterAutoStart"

func xmlEscapeString(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func buildAutoStartTaskXML(exePath, workDir, userID string) string {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-16\"?>\r\n")
	b.WriteString("<Task version=\"1.2\" xmlns=\"http://schemas.microsoft.com/windows/2004/02/mit/task\">\r\n")
	b.WriteString("  <Triggers>\r\n")
	b.WriteString("    <LogonTrigger>\r\n")
	b.WriteString("      <Enabled>true</Enabled>\r\n")
	if strings.TrimSpace(userID) != "" {
		fmt.Fprintf(&b, "      <UserId>%s</UserId>\r\n", xmlEscapeString(userID))
	}
	b.WriteString("    </LogonTrigger>\r\n")
	b.WriteString("  </Triggers>\r\n")
	b.WriteString("  <Principals>\r\n")
	b.WriteString("    <Principal id=\"Author\">\r\n")
	if strings.TrimSpace(userID) != "" {
		fmt.Fprintf(&b, "      <UserId>%s</UserId>\r\n", xmlEscapeString(userID))
	}
	b.WriteString("      <LogonType>InteractiveToken</LogonType>\r\n")
	b.WriteString("      <RunLevel>HighestAvailable</RunLevel>\r\n")
	b.WriteString("    </Principal>\r\n")
	b.WriteString("  </Principals>\r\n")
	b.WriteString("  <Settings>\r\n")
	b.WriteString("    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>\r\n")
	b.WriteString("    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>\r\n")
	b.WriteString("    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>\r\n")
	b.WriteString("    <StartWhenAvailable>true</StartWhenAvailable>\r\n")
	b.WriteString("    <AllowStartOnDemand>true</AllowStartOnDemand>\r\n")
	b.WriteString("    <Enabled>true</Enabled>\r\n")
	b.WriteString("    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>\r\n")
	b.WriteString("  </Settings>\r\n")
	b.WriteString("  <Actions Context=\"Author\">\r\n")
	b.WriteString("    <Exec>\r\n")
	fmt.Fprintf(&b, "      <Command>%s</Command>\r\n", xmlEscapeString(exePath))
	b.WriteString("      <Arguments>--no-browser</Arguments>\r\n")
	if strings.TrimSpace(workDir) != "" {
		fmt.Fprintf(&b, "      <WorkingDirectory>%s</WorkingDirectory>\r\n", xmlEscapeString(workDir))
	}
	b.WriteString("    </Exec>\r\n")
	b.WriteString("  </Actions>\r\n")
	b.WriteString("</Task>\r\n")
	return b.String()
}

func encodeUTF16LEWithBOM(s string) []byte {
	words := utf16.Encode([]rune(s))
	out := make([]byte, 2+len(words)*2)
	out[0] = 0xFF
	out[1] = 0xFE
	for i, w := range words {
		binary.LittleEndian.PutUint16(out[2+i*2:], w)
	}
	return out
}

func decodeMaybeUTF16(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		data := b[2:]
		n := len(data) / 2
		words := make([]uint16, n)
		for i := 0; i < n; i++ {
			words[i] = binary.LittleEndian.Uint16(data[i*2:])
		}
		return string(utf16.Decode(words))
	}
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		data := b[2:]
		n := len(data) / 2
		words := make([]uint16, n)
		for i := 0; i < n; i++ {
			words[i] = binary.BigEndian.Uint16(data[i*2:])
		}
		return string(utf16.Decode(words))
	}
	return string(b)
}

func parseTaskSettingsEnabled(xmlText string) bool {
	// Strip UTF-16 declaration if present so encoding/xml decodes the UTF-8 string cleanly.
	normalized := strings.Replace(xmlText, "encoding=\"UTF-16\"", "encoding=\"UTF-8\"", 1)
	normalized = strings.Replace(normalized, "encoding='UTF-16'", "encoding='UTF-8'", 1)
	var doc struct {
		Settings struct {
			Enabled *bool `xml:"Enabled"`
		} `xml:"Settings"`
	}
	if err := xml.Unmarshal([]byte(normalized), &doc); err != nil {
		// Fall back to true when schtasks returned an existing task XML we could not strictly parse.
		return true
	}
	if doc.Settings.Enabled != nil {
		return *doc.Settings.Enabled
	}
	return true
}

func runSchtasks(args ...string) ([]byte, error) {
	cmd := exec.Command("schtasks.exe", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	return cmd.CombinedOutput()
}

// IsAutoStartEnabled checks whether the UAC-free Windows logon task exists and is enabled.
func IsAutoStartEnabled() bool {
	out, err := runSchtasks("/Query", "/TN", autoStartTaskName, "/XML")
	if err != nil {
		return false
	}
	return parseTaskSettingsEnabled(decodeMaybeUTF16(out))
}

// SetAutoStartEnabled creates or removes the UAC-free Windows logon scheduled task.
func SetAutoStartEnabled(enabled bool) error {
	if !IsElevated() {
		return errors.New("设置免 UAC 开机自启需要管理员权限，请以管理员身份运行本程序")
	}
	if !enabled {
		out, err := runSchtasks("/Delete", "/TN", autoStartTaskName, "/F")
		if err != nil && IsAutoStartEnabled() {
			msg := strings.TrimSpace(decodeMaybeUTF16(out))
			if msg == "" {
				return fmt.Errorf("移除开机自启任务失败: %w", err)
			}
			return fmt.Errorf("移除开机自启任务失败: %s", msg)
		}
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取程序路径失败: %w", err)
	}
	workDir := filepath.Dir(exePath)
	userID := ""
	if u, err := user.Current(); err == nil && strings.TrimSpace(u.Uid) != "" {
		userID = u.Uid
	}

	xmlStr := buildAutoStartTaskXML(exePath, workDir, userID)
	tmpFile, err := os.CreateTemp("", "mar-autostart-*.xml")
	if err != nil {
		return fmt.Errorf("创建临时任务文件失败: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := tmpFile.Write(encodeUTF16LEWithBOM(xmlStr)); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("写入任务文件失败: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("关闭任务文件失败: %w", err)
	}

	out, err := runSchtasks("/Create", "/TN", autoStartTaskName, "/XML", tmpPath, "/F")
	if err != nil {
		msg := strings.TrimSpace(decodeMaybeUTF16(out))
		if msg == "" {
			return fmt.Errorf("创建开机自启任务失败: %w", err)
		}
		return fmt.Errorf("创建开机自启任务失败: %s", msg)
	}
	return nil
}
