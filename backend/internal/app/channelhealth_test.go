package app

import "testing"

func TestParseProbeOutput(t *testing.T) {
	res := parseProbeOutput([]byte(`{"programs":[],"streams":[{"codec_name":"h264","codec_type":"video","width":1280,"height":720},{"codec_name":"eac3","codec_type":"audio"}]}`))
	if !res.ok || res.info != "h264 1280x720, eac3" {
		t.Fatalf("got %+v", res)
	}
	if res := parseProbeOutput([]byte(`{"streams":[]}`)); res.ok || res.err == "" {
		t.Fatalf("a stream without audio or video must fail, got %+v", res)
	}
	if res := parseProbeOutput([]byte(`garbage`)); res.ok {
		t.Fatal("unreadable output must fail")
	}
}
