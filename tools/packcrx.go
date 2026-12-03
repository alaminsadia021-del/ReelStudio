// packcrx packs a Chrome extension folder into a signed CRX3 file for
// registry-based external installation (Chrome/Edge/Brave on Windows).
//
// Usage: go run ./tools/packcrx.go <extensionDir> <keyPEM> <out.crx> <idFile>
//
// The RSA key is generated on first use and reused afterwards. The
// extension ID is derived from the public key (SHA-256, nibbles mapped
// to a-p) and written to idFile so the installer can register it.
package main

import (
	"archive/zip"
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: packcrx <extensionDir> <keyPEM> <out.crx> <idFile>")
		os.Exit(2)
	}
	id, err := pack(os.Args[1], os.Args[2], os.Args[3])
	if err != nil {
		fmt.Fprintln(os.Stderr, "packcrx:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(os.Args[4], []byte(id), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "packcrx:", err)
		os.Exit(1)
	}
	fmt.Println("extension ID:", id)
}

func pack(extDir, keyPath, outPath string) (string, error) {
	key, err := loadOrCreateKey(keyPath)
	if err != nil {
		return "", err
	}
	zipBytes, err := zipDir(extDir)
	if err != nil {
		return "", err
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(pubDER)
	crxID := sum[:16]
	id := idString(crxID)

	// SignedData protobuf: field 1 (crx_id, bytes)
	signedData := append([]byte{0x0A, 0x10}, crxID...)
	// Signature over "CRX3 SignedData\0" + uint32le(len) + signedData + zip
	var toSign bytes.Buffer
	toSign.WriteString("CRX3 SignedData\x00")
	_ = binary.Write(&toSign, binary.LittleEndian, uint32(len(signedData)))
	toSign.Write(signedData)
	toSign.Write(zipBytes)
	digest := sha256.Sum256(toSign.Bytes())
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	// AsymmetricKeyProof: field 1 public_key, field 2 signature
	proof := append(protoBytes(1, pubDER), protoBytes(2, sig)...)
	// CrxFileHeader: field 2 sha256_with_rsa (proof), field 10000 signed_header_data
	header := append(protoBytes(2, proof), protoBytes(10000, signedData)...)

	var out bytes.Buffer
	out.WriteString("Cr24")
	_ = binary.Write(&out, binary.LittleEndian, uint32(3))
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(header)))
	out.Write(header)
	out.Write(zipBytes)
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(outPath, out.Bytes(), 0o644); err != nil {
		return "", err
	}
	return id, nil
}

func idString(crxID []byte) string {
	b := make([]byte, 0, 32)
	for _, c := range crxID {
		b = append(b, 'a'+(c>>4), 'a'+(c&0x0F))
	}
	return string(b)
}

func protoVarint(n uint64) []byte {
	var b []byte
	for n >= 0x80 {
		b = append(b, byte(n)|0x80)
		n >>= 7
	}
	return append(b, byte(n))
}

func protoBytes(field int, data []byte) []byte {
	out := protoVarint(uint64(field<<3 | 2))
	out = append(out, protoVarint(uint64(len(data)))...)
	return append(out, data...)
}

func loadOrCreateKey(path string) (*rsa.PrivateKey, error) {
	if b, err := os.ReadFile(path); err == nil {
		block, _ := pem.Decode(b)
		if block == nil {
			return nil, fmt.Errorf("bad key file %s", path)
		}
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	der := x509.MarshalPKCS1PrivateKey(key)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func zipDir(dir string) ([]byte, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			return nil, err
		}
		w, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
