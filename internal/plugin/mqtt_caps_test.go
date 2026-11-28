package plugin

import "testing"

// TestCapsOfMQTT permissions.mqtt → Caps.MQTT 的映射（loader.go capsOf）。
func TestCapsOfMQTT(t *testing.T) {
	if !capsOf(permissions{MQTT: true}).MQTT {
		t.Fatal("permissions.mqtt=true 应映射 Caps.MQTT=true")
	}
	if capsOf(permissions{}).MQTT {
		t.Fatal("未声明 permissions.mqtt 时 Caps.MQTT 应为 false")
	}
}

// TestManifestMQTTPermission mqtt-generic 的 plugin.yaml 声明 permissions.mqtt，
// 经 readManifest + capsOf 后得到 Caps.MQTT=true。
func TestManifestMQTTPermission(t *testing.T) {
	m, err := readManifest("../../plugins/mqtt-generic")
	if err != nil {
		t.Fatalf("读取 mqtt-generic 清单: %v", err)
	}
	if !m.Permissions.MQTT {
		t.Fatal("mqtt-generic 应声明 permissions.mqtt: true")
	}
	if !capsOf(m.Permissions).MQTT {
		t.Fatal("capsOf 应把 permissions.mqtt 映射为 Caps.MQTT")
	}
}
