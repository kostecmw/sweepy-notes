// Package protocol checks the test vectors of docs/protocol.md with an implementation that
// shares nothing with the client. The client tests use the same file.
package protocol

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"

	"sweepy/internal/notes"
)

var update = flag.Bool("update", false, "write the vectors")

const path = "../../web/src/protocol/vectors.json"

// Everything but the name and the links is in hex, texts too: some have invisible characters.
type vector struct {
	Name           string `json:"name"`
	ID             string `json:"id"`
	S              string `json:"s"`
	M              string `json:"m"`
	IV             string `json:"iv"`
	Text           string `json:"text"`
	Files          []file `json:"files"`
	ReadLink       string `json:"read_link"` // path and fragment
	ManageLink     string `json:"manage_link"`
	ReadToken      string `json:"read_token"`
	ManageToken    string `json:"manage_token"`
	ReadHash       string `json:"read_hash"`
	ManageHash     string `json:"manage_hash"`
	Plaintext      string `json:"plaintext"`
	Container      string `json:"container"`
	ContainerKey   string `json:"container_key"`
	AdditionalData string `json:"additional_data"`
}

type file struct {
	Name string `json:"name"`
	Data string `json:"data"`
}

func sequence(start, size int) string {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(start + i)
	}
	return hex.EncodeToString(b)
}

func hash(label string, size int) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:size])
}

func text(s string) string { return hex.EncodeToString([]byte(s)) }

// inputs are the chosen parts of the vectors. The first one is in the protocol document.
func inputs() []vector {
	other := func(name, content string, files ...file) vector {
		if files == nil {
			files = []file{}
		}
		return vector{
			Name: name, ID: hash(name+" id", 16), S: hash(name+" s", 32), M: hash(name+" m", 32), IV: hash(name+" iv", 12),
			Text: text(content), Files: files,
		}
	}
	var many []file
	for i := range 10 {
		many = append(many, file{text(strings.Repeat("я", 127) + string(rune('0'+i))), strings.Repeat("5a", i)})
	}
	return []vector{
		{
			Name: "protocol document", ID: sequence(0, 16), S: sequence(0x20, 32), M: sequence(0x40, 32), IV: sequence(0x60, 12),
			Text: text("hi"), Files: []file{{text("a.txt"), "41"}},
		},
		other("smallest", "x"),
		other("unicode with byte order mark", "\ufeffпривет 🦊\r\n\x00 e\u0301 \u202e"),
		other("file only", "", file{text("photo.jpg"), "ffd8ff00"}),
		other("empty file only", "", file{text("empty"), ""}),
		other("equal names", "t", file{text("a"), "01"}, file{text("a"), "02"}, file{text("\ufeffa"), ""}),
		other("largest table", strings.Repeat("é", 2048), many...),
	}
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// derive fills in everything that follows from the inputs.
func derive(t *testing.T, v vector) vector {
	t.Helper()
	id, s, m, iv := unhex(t, v.ID), unhex(t, v.S), unhex(t, v.M), unhex(t, v.IV)
	key := func(secret []byte, info string) []byte {
		k, err := hkdf.Key(sha256.New, secret, id, info, 32)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	readToken, manageToken := notes.Token(key(s, "sweepy/v1/read")), notes.Token(key(m, "sweepy/v1/manage"))
	// The hashes are made by the code of the server.
	readHash, manageHash := readToken.Hash(), manageToken.Hash()
	k := key(s, "sweepy/v1/encryption")

	var plain []byte
	plain = binary.BigEndian.AppendUint32(plain, uint32(len(unhex(t, v.Text))))
	plain = append(plain, unhex(t, v.Text)...)
	plain = append(plain, byte(len(v.Files)))
	var data []byte
	for _, f := range v.Files {
		name, content := unhex(t, f.Name), unhex(t, f.Data)
		plain = binary.BigEndian.AppendUint16(plain, uint16(len(name)))
		plain = append(plain, name...)
		plain = binary.BigEndian.AppendUint32(plain, uint32(len(content)))
		data = append(data, content...)
	}
	plain = append(plain, data...)

	header := []byte("SWPY\x01")
	aad := bytes.Join([][]byte{[]byte("sweepy/v1/container"), id, header}, nil)
	block, err := aes.NewCipher(k)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	container := bytes.Join([][]byte{header, iv, gcm.Seal(nil, iv, plain, aad)}, nil)

	b64 := base64.RawURLEncoding.EncodeToString
	v.ReadLink = "/n/" + b64(id) + "#v1." + b64(s)
	v.ManageLink = "/m/" + b64(id) + "#v1." + b64(m)
	v.ReadToken, v.ManageToken = hex.EncodeToString(readToken[:]), hex.EncodeToString(manageToken[:])
	v.ReadHash, v.ManageHash = hex.EncodeToString(readHash[:]), hex.EncodeToString(manageHash[:])
	v.Plaintext, v.Container = hex.EncodeToString(plain), hex.EncodeToString(container)
	v.ContainerKey, v.AdditionalData = hex.EncodeToString(k), hex.EncodeToString(aad)
	return v
}

func TestVectors(t *testing.T) {
	var want []vector
	for _, v := range inputs() {
		want = append(want, derive(t, v))
	}
	encoded, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	if *update {
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, encoded) {
		t.Errorf("%s differs; a changed vector means a changed protocol", path)
	}
}

// The document and the file must not drift apart.
func TestDocumentHasTheVector(t *testing.T) {
	doc, err := os.ReadFile("../../docs/protocol.md")
	if err != nil {
		t.Fatal(err)
	}
	v := derive(t, inputs()[0])
	for name, value := range map[string]string{
		"K": v.ContainerKey, "R": v.ReadToken, "T": v.ManageToken, "SHA-256(R)": v.ReadHash, "SHA-256(T)": v.ManageHash,
		"plaintext": v.Plaintext, "container": v.Container,
	} {
		if !strings.Contains(string(doc), value) {
			t.Errorf("docs/protocol.md does not contain the %s of the vector", name)
		}
	}
	for _, v := range inputs() {
		if size := len(derive(t, v).Container) / 2; size < notes.MinContainerSize || size > notes.MaxContainerSize {
			t.Errorf("%s: %d bytes are refused by the server", v.Name, size)
		}
	}
}
