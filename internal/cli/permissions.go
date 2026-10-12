package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// ClaudePermissionArgs komut öneklerini Claude Code'un izin flag'lerine çevirir.
// --allowedTools değişken sayıda argüman aldığı için sonuç argüman listesinin sonuna eklenmelidir.
func ClaudePermissionArgs(allow, deny []string) []string {
	var args []string
	add := func(flag string, cmds []string) {
		if len(cmds) == 0 {
			return
		}
		args = append(args, flag)
		for _, c := range cmds {
			args = append(args, "Bash("+c+")", "Bash("+c+" *)")
		}
	}
	add("--disallowedTools", deny)
	add("--allowedTools", allow)
	return args
}

// AntigravitySettingsPath agy'nin kullanıcı ayar dosyası.
func AntigravitySettingsPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

// SyncAntigravityPermissions eksik command(...) kurallarını agy ayar dosyasına ekler ve eklenen
// kural sayısını döndürür. Var olan kurallara ve diğer ayarlara dokunmaz, hiçbir kuralı silmez.
func SyncAntigravityPermissions(path string, allow, deny []string) (int, error) {
	settings := map[string]any{}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &settings); err != nil {
			return 0, fmt.Errorf("%s: %w", path, err)
		}
	}
	perms, _ := settings["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
	}
	added := 0
	merge := func(key string, cmds []string) {
		list, _ := perms[key].([]any)
		have := map[any]bool{}
		for _, r := range list {
			have[r] = true
		}
		for _, c := range cmds {
			if rule := "command(" + c + ")"; !have[rule] {
				list = append(list, rule)
				have[rule] = true
				added++
			}
		}
		if len(list) > 0 {
			perms[key] = list
		}
	}
	merge("allow", allow)
	merge("deny", deny)
	if added == 0 {
		return 0, nil
	}
	settings["permissions"] = perms
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return 0, err
	}
	return added, os.WriteFile(path, append(out, '\n'), 0o600)
}
