// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package gb28181

import (
	"strings"
	"testing"

	"github.com/yejinlei/quickmedia/kernel/registry"
)

func TestSIPRegisterParseAnd200OK(t *testing.T) {
	if _, err := registry.SelectAdapter("gb28181", true, true); err != nil {
		t.Fatalf("SelectAdapter(gb28181): %v", err)
	}

	raw := "REGISTER sip:34020000002000000001@192.168.1.10:5060 SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP 192.168.1.100:5060;branch=z9hG4bK1234\r\n" +
		"From: <sip:34020000001320000001@3402000000>;tag=abc\r\n" +
		"To: <sip:34020000001320000001@3402000000>\r\n" +
		"Call-ID: call-001@192.168.1.100\r\n" +
		"CSeq: 1 REGISTER\r\n" +
		"Content-Length: 0\r\n\r\n"

	msg, err := ParseSIP(raw)
	if err != nil {
		t.Fatalf("ParseSIP: %v", err)
	}
	if msg.IsResponse || msg.Method != "REGISTER" || msg.Headers["Call-ID"] != "call-001@192.168.1.100" {
		t.Fatalf("unexpected parsed SIP: %+v", msg)
	}

	resp := BuildResponse(msg, 200, "OK", "")
	if !strings.HasPrefix(resp, "SIP/2.0 200 OK\r\n") || !strings.Contains(resp, "Call-ID: call-001@192.168.1.100") {
		t.Fatalf("unexpected SIP response:\n%s", resp)
	}
}
