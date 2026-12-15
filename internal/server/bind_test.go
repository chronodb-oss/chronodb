package server

import (
	"testing"
)

func TestCheckBindAuth(t *testing.T) {
	t.Setenv("CHRONODB_PASSWORD", "")
	if err := CheckBindAuth("127.0.0.1:50051", false); err != nil {
		t.Fatalf("loopback: %v", err)
	}
	if err := CheckBindAuth("localhost:50051", false); err != nil {
		t.Fatalf("localhost: %v", err)
	}
	if err := CheckBindAuth("0.0.0.0:50051", false); err == nil {
		t.Fatal("want refuse non-loopback without password")
	}
	if err := CheckBindAuth(":50051", false); err == nil {
		t.Fatal("want refuse bare port without password")
	}
	if err := CheckBindAuth("0.0.0.0:50051", true); err != nil {
		t.Fatalf("allowInsecure: %v", err)
	}

	t.Setenv("CHRONODB_PASSWORD", "secret")
	if err := CheckBindAuth("0.0.0.0:50051", false); err != nil {
		t.Fatalf("with password: %v", err)
	}
}
