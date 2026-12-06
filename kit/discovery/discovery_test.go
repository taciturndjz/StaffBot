package discovery

import "testing"

func TestDialGRPC(t *testing.T) {
	if _, err := DialGRPC(""); err == nil {
		t.Fatal("空地址必须报错（fail-closed）")
	}
	conn, err := DialGRPC("127.0.0.1:9083")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.CanonicalTarget() == "" {
		t.Fatal("连接目标为空")
	}
}
