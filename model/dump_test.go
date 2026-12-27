package model

import "testing"

func TestDumpRecordWithoutDownloadURL_DoesNotMutateShared(t *testing.T) {
	shared := &DumpRecord{ID: "d1", ObjectName: "ns/svc/pod/x.hprof", DownloadURL: "http://minio/presigned"}

	got := shared.WithoutDownloadURL()

	if got.DownloadURL != "" || got.ID != "d1" || got.ObjectName != "ns/svc/pod/x.hprof" {
		t.Errorf("裁剪结果 = %+v, want 仅清空 DownloadURL", got)
	}
	if shared.DownloadURL != "http://minio/presigned" {
		t.Errorf("内存中的共享记录被改动: %q", shared.DownloadURL)
	}
}
