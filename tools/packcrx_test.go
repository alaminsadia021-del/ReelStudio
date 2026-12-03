package main

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// parse one protobuf bytes field at b[off:], returns field number, value, next offset
func parseField(b []byte, off int) (int, []byte, int) {
	var tag uint64
	shift := uint(0)
	for {
		c := b[off]
		off++
		tag |= uint64(c&0x7F) << shift
		shift += 7
		if c&0x80 == 0 {
			break
		}
	}
	field := int(tag >> 3)
	var ln uint64
	shift = 0
	for {
		c := b[off]
		off++
		ln |= uint64(c&0x7F) << shift
		shift += 7
		if c&0x80 == 0 {
			break
		}
	}
	return field, b[off : off+int(ln)], off + int(ln)
}

func TestPackCRX3(t *testing.T) {
	dir := t.TempDir()
	ext := filepath.Join(dir, "ext")
	if err := os.MkdirAll(filepath.Join(ext, "icons"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ext, "manifest.json"), []byte(`{"manifest_version":3,"name":"T","version":"1.0.0"}`), 0o644)
	_ = os.WriteFile(filepath.Join(ext, "icons", "i.png"), []byte{1, 2, 3}, 0o644)
	crxPath := filepath.Join(dir, "out.crx")
	id, err := pack(ext, filepath.Join(dir, "key.pem"), crxPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 32 {
		t.Fatalf("bad id %q", id)
	}
	data, err := os.ReadFile(crxPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data[:4]) != "Cr24" || binary.LittleEndian.Uint32(data[4:8]) != 3 {
		t.Fatal("bad magic/version")
	}
	hlen := int(binary.LittleEndian.Uint32(data[8:12]))
	header := data[12 : 12+hlen]
	zipBytes := data[12+hlen:]
	if !bytes.HasPrefix(zipBytes, []byte("PK\x03\x04")) {
		t.Fatal("zip payload missing")
	}
	var proof, signedData []byte
	for off := 0; off < len(header); {
		f, v, next := parseField(header, off)
		switch f {
		case 2:
			proof = v
		case 10000:
			signedData = v
		}
		off = next
	}
	var pubDER, sig []byte
	for off := 0; off < len(proof); {
		f, v, next := parseField(proof, off)
		switch f {
		case 1:
			pubDER = v
		case 2:
			sig = v
		}
		off = next
	}
	// crx_id must match SHA256(pub)[:16] and the returned ID string
	sum := sha256.Sum256(pubDER)
	if idString(sum[:16]) != id {
		t.Fatal("id mismatch")
	}
	f, crxID, _ := parseField(signedData, 0)
	if f != 1 || !bytes.Equal(crxID, sum[:16]) {
		t.Fatal("signed crx_id mismatch")
	}
	// verify signature
	pubAny, err := x509.ParsePKIXPublicKey(pubDER)
	if err != nil {
		t.Fatal(err)
	}
	pub := pubAny.(*rsa.PublicKey)
	var toSign bytes.Buffer
	toSign.WriteString("CRX3 SignedData\x00")
	_ = binary.Write(&toSign, binary.LittleEndian, uint32(len(signedData)))
	toSign.Write(signedData)
	toSign.Write(zipBytes)
	digest := sha256.Sum256(toSign.Bytes())
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatal("signature verify failed:", err)
	}
	// stable ID across repack with same key
	id2, err := pack(ext, filepath.Join(dir, "key.pem"), crxPath)
	if err != nil || id2 != id {
		t.Fatalf("id not stable: %q vs %q (%v)", id, id2, err)
	}
}
