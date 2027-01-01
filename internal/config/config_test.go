package config

import "testing"

func base(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("MYVOIP_SECRET_KEY", "k")
	t.Setenv("MYVOIP_PUBLIC_URL", "http://192.168.1.20")
}

func TestDefaultsAllowPlainLANSetup(t *testing.T) {
	base(t)
	c, err := Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if c.SIPTransport != "udp" || c.SIPProxyPort != 5060 || c.SIPSRTP != "optional" {
		t.Fatalf("%+v", c)
	}
}

func TestTLSDefaultPort(t *testing.T) {
	base(t)
	t.Setenv("SIP_TRANSPORT", "TLS")
	c, err := Load(false)
	if err != nil || c.SIPProxyPort != 5061 {
		t.Fatalf("%v %d", err, c.SIPProxyPort)
	}
}

func TestAllowedClientCIDRs(t *testing.T) {
	base(t)
	t.Setenv("MYVOIP_ALLOWED_CLIENT_CIDRS", "100.64.0.0/10, fd7a:115c:a1e0::/48")
	c, err := Load(false)
	if err != nil || len(c.AllowedClients) != 2 {
		t.Fatalf("%v %v", err, c.AllowedClients)
	}
	t.Setenv("MYVOIP_ALLOWED_CLIENT_CIDRS", "100.64.0.0")
	if _, err := Load(false); err == nil {
		t.Fatal("invalid CIDR accepted")
	}
}

func TestRejectsUnknownValues(t *testing.T) {
	base(t)
	t.Setenv("SIP_TRANSPORT", "sctp")
	t.Setenv("SIP_SRTP", "always")
	t.Setenv("MYVOIP_PUBLIC_URL", "ftp://x")
	if _, err := Load(false); err == nil {
		t.Fatal("expected error")
	}
}

func TestWebConsoleSettings(t *testing.T) {
	base(t)
	c, err := Load(false)
	if err != nil || c.Web.Enabled {
		t.Fatalf("web console should be off by default: %v %+v", err, c.Web)
	}
	t.Setenv("DISCORD_CLIENT_ID", "id")
	t.Setenv("DISCORD_CLIENT_SECRET", "secret")
	if _, err := Load(false); err == nil {
		t.Fatal("web console without admins accepted")
	}
	t.Setenv("MYVOIP_ADMIN_DISCORD_IDS", "111, 222")
	t.Setenv("DISCORD_ROLE_IDS", "r1")
	if _, err := Load(false); err == nil {
		t.Fatal("roles without guild accepted")
	}
	t.Setenv("DISCORD_GUILD_ID", "g1")
	c, err = Load(false)
	if err != nil || !c.Web.Enabled || len(c.Web.AdminIDs) != 2 || c.Web.AdminIDs[1] != "222" || c.Web.MaxPhonesPerUser != 3 {
		t.Fatalf("%v %+v", err, c.Web)
	}
	// 利用者が設定できる PBX は、既定で Tailnet のアドレス帯だけ
	if len(c.Web.AllowedPBX) != 2 || c.Web.AllowedPBX[0].String() != "100.64.0.0/10" {
		t.Fatalf("AllowedPBX = %v", c.Web.AllowedPBX)
	}
	t.Setenv("MYVOIP_ALLOWED_PBX_CIDRS", "100.64.0.0")
	if _, err := Load(false); err == nil {
		t.Fatal("invalid PBX CIDR accepted")
	}
}

func TestRelayWithoutDefaultPBX(t *testing.T) {
	base(t)
	t.Setenv("RELAY_ENABLED", "true")
	// 利用者がそれぞれ自分の PBX を設定する構成では、既定の PBX はなくてもよい
	if _, err := Load(false); err != nil {
		t.Fatal(err)
	}
}

func TestReviewEnvironmentSettings(t *testing.T) {
	base(t)
	c, err := Load(false)
	if err != nil || c.ReusableEnrollment || c.RelayIPv6 {
		t.Fatalf("must be off by default: %v %+v", err, c)
	}
	t.Setenv("RELAY_IPV6", "true")
	if _, err := Load(false); err == nil {
		t.Fatal("RELAY_IPV6 without relay mode accepted")
	}
	t.Setenv("RELAY_ENABLED", "true")
	t.Setenv("RELAY_SIP_PORT", "5070")
	t.Setenv("MYVOIP_REUSABLE_ENROLLMENT_CODES", "true")
	c, err = Load(false)
	if err != nil || !c.ReusableEnrollment || !c.RelayIPv6 || c.RelaySIPPort != 5070 {
		t.Fatalf("%v %+v", err, c)
	}
	// 利用者がいる環境（Web 管理画面）では、使い回せる登録コードを有効にできない
	t.Setenv("DISCORD_CLIENT_ID", "id")
	t.Setenv("DISCORD_CLIENT_SECRET", "secret")
	t.Setenv("MYVOIP_ADMIN_DISCORD_IDS", "111")
	if _, err := Load(false); err == nil {
		t.Fatal("reusable codes accepted together with the web console")
	}
}

// 環境の名前は反映元のブランチ名からも決まり、指定がなければ本番とみなす
func TestEnvironmentName(t *testing.T) {
	base(t)
	for value, want := range map[string]string{
		"": "", "main": "", "production": "", "develop": "開発環境", "Development": "開発環境", "検証環境": "検証環境",
	} {
		t.Setenv("MYVOIP_ENVIRONMENT", value)
		if c, err := Load(false); err != nil || c.Environment != want {
			t.Fatalf("%q: %q %v", value, c.Environment, err)
		}
	}
}
