package main

// Windows Hello / platform biometric login via WebAuthn (RP ID "localhost").
// Registration parses the attestation authData + COSE EC2 key with a minimal
// CBOR decoder; login verifies the ECDSA P-256 assertion signature.

import (
	crand "crypto/rand"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
)

var (
	waChallenges = map[string][]byte{} // email or "reg:<userID>" -> challenge
	waMu         sync.Mutex
)

func waSetChallenge(key string, ch []byte) {
	waMu.Lock()
	waChallenges[key] = ch
	waMu.Unlock()
}

func waTakeChallenge(key string) []byte {
	waMu.Lock()
	defer waMu.Unlock()
	ch := waChallenges[key]
	delete(waChallenges, key)
	return ch
}

// ---- minimal CBOR decoder ----

type cborReader struct {
	b   []byte
	pos int
}

func (r *cborReader) readByte() (byte, error) {
	if r.pos >= len(r.b) {
		return 0, fmt.Errorf("cbor eof")
	}
	v := r.b[r.pos]
	r.pos++
	return v, nil
}

func (r *cborReader) readN(n int) ([]byte, error) {
	if r.pos+n > len(r.b) {
		return nil, fmt.Errorf("cbor eof")
	}
	v := r.b[r.pos : r.pos+n]
	r.pos += n
	return v, nil
}

func (r *cborReader) decode() (any, error) {
	ib, err := r.readByte()
	if err != nil {
		return nil, err
	}
	major := ib >> 5
	ai := ib & 0x1f
	var arg uint64
	switch {
	case ai < 24:
		arg = uint64(ai)
	case ai == 24:
		b, err := r.readByte()
		if err != nil {
			return nil, err
		}
		arg = uint64(b)
	case ai == 25:
		bs, err := r.readN(2)
		if err != nil {
			return nil, err
		}
		arg = uint64(binary.BigEndian.Uint16(bs))
	case ai == 26:
		bs, err := r.readN(4)
		if err != nil {
			return nil, err
		}
		arg = uint64(binary.BigEndian.Uint32(bs))
	case ai == 27:
		bs, err := r.readN(8)
		if err != nil {
			return nil, err
		}
		arg = binary.BigEndian.Uint64(bs)
	default:
		return nil, fmt.Errorf("cbor unsupported ai %d", ai)
	}
	switch major {
	case 0:
		return int64(arg), nil
	case 1:
		return -1 - int64(arg), nil
	case 2:
		return r.readN(int(arg))
	case 3:
		bs, err := r.readN(int(arg))
		if err != nil {
			return nil, err
		}
		return string(bs), nil
	case 4:
		arr := make([]any, 0, arg)
		for i := uint64(0); i < arg; i++ {
			v, err := r.decode()
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		return arr, nil
	case 5:
		m := map[any]any{}
		for i := uint64(0); i < arg; i++ {
			k, err := r.decode()
			if err != nil {
				return nil, err
			}
			v, err := r.decode()
			if err != nil {
				return nil, err
			}
			m[k] = v
		}
		return m, nil
	case 7:
		// simple / float — only need to skip correctly for our payloads
		if ai == 25 || ai == 26 || ai == 27 {
			return float64(arg), nil
		}
		return arg, nil
	}
	return nil, fmt.Errorf("cbor unsupported major %d", major)
}

func cborDecode(b []byte) (any, error) {
	r := &cborReader{b: b}
	return r.decode()
}

// ---- WebAuthn helpers ----

type clientData struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Origin    string `json:"origin"`
}

func verifyClientData(raw []byte, wantType string, challenge []byte) error {
	var cd clientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return fmt.Errorf("clientData parse failed")
	}
	if cd.Type != wantType {
		return fmt.Errorf("clientData type mismatch")
	}
	got, err := b64urlDecode(cd.Challenge)
	if err != nil || string(got) != string(challenge) {
		return fmt.Errorf("challenge mismatch")
	}
	if !strings.Contains(cd.Origin, "localhost") {
		return fmt.Errorf("origin mismatch")
	}
	return nil
}

func parseAttestedKey(authData []byte) (credID, x, y []byte, err error) {
	if len(authData) < 37 {
		return nil, nil, nil, fmt.Errorf("authData too short")
	}
	rpHash := sha256.Sum256([]byte("localhost"))
	if string(authData[:32]) != string(rpHash[:]) {
		return nil, nil, nil, fmt.Errorf("rpIdHash mismatch")
	}
	flags := authData[32]
	if flags&0x01 == 0 {
		return nil, nil, nil, fmt.Errorf("user presence missing")
	}
	if flags&0x40 == 0 {
		return nil, nil, nil, fmt.Errorf("attested credential data missing")
	}
	rest := authData[37:]
	if len(rest) < 18 {
		return nil, nil, nil, fmt.Errorf("attested data too short")
	}
	credLen := int(binary.BigEndian.Uint16(rest[16:18]))
	if len(rest) < 18+credLen {
		return nil, nil, nil, fmt.Errorf("credId truncated")
	}
	credID = rest[18 : 18+credLen]
	coseBytes := rest[18+credLen:]
	v, err := cborDecode(coseBytes)
	if err != nil {
		return nil, nil, nil, err
	}
	m, ok := v.(map[any]any)
	if !ok {
		return nil, nil, nil, fmt.Errorf("cose key not a map")
	}
	xv, ok1 := m[int64(-2)].([]byte)
	yv, ok2 := m[int64(-3)].([]byte)
	if !ok1 || !ok2 {
		return nil, nil, nil, fmt.Errorf("cose key missing x/y")
	}
	return credID, xv, yv, nil
}

// ---- handlers ----

func handleWebAuthnRegisterBegin(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	ch := make([]byte, 32)
	randBytes(ch)
	waSetChallenge(fmt.Sprintf("reg:%d", u.ID), ch)
	uidBytes := []byte(fmt.Sprintf("user-%d", u.ID))
	writeJSON(w, 200, map[string]any{
		"challenge": b64url(ch),
		"rp":        map[string]any{"id": "localhost", "name": "ReelStudio AI"},
		"user":      map[string]any{"id": b64url(uidBytes), "name": u.Email, "displayName": u.Name},
		"pubKeyCredParams": []map[string]any{{"type": "public-key", "alg": -7}},
		"timeout":          60000,
		"attestation":      "none",
		"authenticatorSelection": map[string]any{
			"authenticatorAttachment": "platform",
			"userVerification":        "preferred",
		},
	})
}

func randBytes(b []byte) {
	_, _ = crand.Read(b)
}

func handleWebAuthnRegisterFinish(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Response struct {
			ClientDataJSON    string `json:"clientDataJSON"`
			AttestationObject string `json:"attestationObject"`
		} `json:"response"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	ch := waTakeChallenge(fmt.Sprintf("reg:%d", u.ID))
	if ch == nil {
		writeErr(w, 400, "আবার চেষ্টা করুন")
		return
	}
	cdRaw, err := b64urlDecode(req.Response.ClientDataJSON)
	if err != nil || verifyClientData(cdRaw, "webauthn.create", ch) != nil {
		writeErr(w, 400, "বায়োমেট্রিক যাচাই ব্যর্থ")
		return
	}
	attRaw, err := b64urlDecode(req.Response.AttestationObject)
	if err != nil {
		writeErr(w, 400, "বায়োমেট্রিক তথ্য পড়া যায়নি")
		return
	}
	v, err := cborDecode(attRaw)
	if err != nil {
		writeErr(w, 400, "বায়োমেট্রিক তথ্য পড়া যায়নি")
		return
	}
	m, ok := v.(map[any]any)
	if !ok {
		writeErr(w, 400, "বায়োমেট্রিক তথ্য পড়া যায়নি")
		return
	}
	authData, ok := m["authData"].([]byte)
	if !ok {
		writeErr(w, 400, "authData পাওয়া যায়নি")
		return
	}
	credID, x, y, err := parseAttestedKey(authData)
	if err != nil {
		writeErr(w, 400, "বায়োমেট্রিক কী পড়া যায়নি: "+err.Error())
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	real := findUser(u.ID)
	if real == nil {
		writeErr(w, 404, "ইউজার পাওয়া যায়নি")
		return
	}
	real.WebAuthn = &WebAuthnCred{CredID: b64url(credID), X: b64url(x), Y: b64url(y)}
	notifyLocked(real.ID, "security", "বায়োমেট্রিক (Windows Hello) লগইন চালু হয়েছে।")
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleWebAuthnLoginBegin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	email := strings.ToLower(strings.TrimSpace(req.Email))
	storeMu.Lock()
	u := findUserByEmail(email)
	storeMu.Unlock()
	if u == nil || u.WebAuthn == nil {
		writeErr(w, 404, "এই অ্যাকাউন্টে বায়োমেট্রিক সেটআপ নেই — পাসওয়ার্ড দিয়ে লগইন করে Settings থেকে চালু করুন")
		return
	}
	ch := make([]byte, 32)
	randBytes(ch)
	waSetChallenge("login:"+email, ch)
	writeJSON(w, 200, map[string]any{
		"challenge": b64url(ch),
		"rpId":      "localhost",
		"timeout":   60000,
		"userVerification": "preferred",
		"allowCredentials": []map[string]any{{"type": "public-key", "id": u.WebAuthn.CredID}},
	})
}

func handleWebAuthnLoginFinish(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Response struct {
			ClientDataJSON    string `json:"clientDataJSON"`
			AuthenticatorData string `json:"authenticatorData"`
			Signature         string `json:"signature"`
		} `json:"response"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	ch := waTakeChallenge("login:" + email)
	if ch == nil {
		writeErr(w, 400, "আবার চেষ্টা করুন")
		return
	}
	storeMu.Lock()
	u := findUserByEmail(email)
	storeMu.Unlock()
	if u == nil || u.WebAuthn == nil {
		writeErr(w, 404, "বায়োমেট্রিক সেটআপ নেই")
		return
	}
	cdRaw, err := b64urlDecode(req.Response.ClientDataJSON)
	if err != nil || verifyClientData(cdRaw, "webauthn.get", ch) != nil {
		writeErr(w, 401, "বায়োমেট্রিক যাচাই ব্যর্থ")
		return
	}
	authData, err := b64urlDecode(req.Response.AuthenticatorData)
	if err != nil || len(authData) < 37 {
		writeErr(w, 401, "বায়োমেট্রিক যাচাই ব্যর্থ")
		return
	}
	rpHash := sha256.Sum256([]byte("localhost"))
	if string(authData[:32]) != string(rpHash[:]) || authData[32]&0x01 == 0 {
		writeErr(w, 401, "বায়োমেট্রিক যাচাই ব্যর্থ")
		return
	}
	sig, err := b64urlDecode(req.Response.Signature)
	if err != nil {
		writeErr(w, 401, "বায়োমেট্রিক যাচাই ব্যর্থ")
		return
	}
	xb, _ := b64urlDecode(u.WebAuthn.X)
	yb, _ := b64urlDecode(u.WebAuthn.Y)
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(xb), Y: new(big.Int).SetBytes(yb)}
	cdHash := sha256.Sum256(cdRaw)
	signed := append(append([]byte{}, authData...), cdHash[:]...)
	digest := sha256.Sum256(signed)
	if !ecdsa.VerifyASN1(pub, digest[:], sig) {
		writeErr(w, 401, "বায়োমেট্রিক যাচাই ব্যর্থ")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	real := findUserByEmail(email)
	if real == nil || real.Suspended {
		writeErr(w, 403, "অ্যাকাউন্ট বন্ধ আছে")
		return
	}
	setSession(w, real.ID)
	writeJSON(w, 200, map[string]any{"user": publicUser(real)})
}
