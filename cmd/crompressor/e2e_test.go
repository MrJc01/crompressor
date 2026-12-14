//go:build !wasm

package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestE2E_FullBinaryWorkflow compiles the real crompressor binary and runs
// black-box end-to-end tests covering train, pack, unpack, verify, info, grep,
// --encrypt/--decrypt, --kdf (preset + custom), --brain-encrypt, encrypted
// passthrough streaming, and --update --append-only retrocompatibility.
func TestE2E_FullBinaryWorkflow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping E2E binary test in -short mode")
	}

	dir := t.TempDir()
	binPath := filepath.Join(dir, "crompressor")

	// 1. Build real binary
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("E2E build failed: %v\n%s", err, string(out))
	}

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("crompressor %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
		}
		return string(out)
	}

	runExpectFail := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected crompressor %s to fail, but it succeeded:\n%s", strings.Join(args, " "), string(out))
		}
		return string(out)
	}

	// Prepare corpus with known tokens + boundary-spanning token
	corpusDir := filepath.Join(dir, "corpus_v1")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		t.Fatal(err)
	}
	blk0 := bytes.Repeat([]byte("A"), 4096)
	copy(blk0[120:], "E2E_BRAIN_TOKEN")
	copy(blk0[4088:], "CROSS_BN")
	blk1 := bytes.Repeat([]byte("B"), 4096)
	copy(blk1[0:], "DRY_MATCH")

	baseData := append(bytes.Clone(blk0), blk1...)
	baseData = append(baseData, bytes.Repeat(blk0, 8)...)
	basePath := filepath.Join(corpusDir, "project_v1.bin")
	if err := os.WriteFile(basePath, baseData, 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Train brain_v1
	brainV1 := filepath.Join(dir, "brain_v1.cromdb")
	run("train", "-i", corpusDir, "-o", brainV1, "-k", "4096", "-s", "1000")

	// 3. Pack known file -> unpack -> verify
	v1Crom := filepath.Join(dir, "v1.crom")
	v1Out := filepath.Join(dir, "v1_out.bin")
	run("pack", "-i", basePath, "-o", v1Crom, "-c", brainV1)
	run("unpack", "-i", v1Crom, "-o", v1Out, "-c", brainV1)
	run("verify", "--original", basePath, "--restored", v1Out)

	// 4. Modified file (+19 bytes at byte 0 + unseen literal tail) -> rolling hash resilience
	modData := append([]byte("INSERTED_AT_BYTE_0!"), baseData...)
	modData = append(modData, []byte("...E2E_LITERAL_ONLY_MARKER...")...)
	modPath := filepath.Join(dir, "project_v2.bin")
	if err := os.WriteFile(modPath, modData, 0o644); err != nil {
		t.Fatal(err)
	}
	v2Crom := filepath.Join(dir, "v2.crom")
	v2Out := filepath.Join(dir, "v2_out.bin")
	run("pack", "-i", modPath, "-o", v2Crom, "-c", brainV1)
	run("unpack", "-i", v2Crom, "-o", v2Out, "-c", brainV1)
	run("verify", "--original", modPath, "--restored", v2Out)

	// 5. Info output check (Block Table + Literals)
	infoOut := run("info", "-i", v2Crom)
	if !strings.Contains(infoOut, "Block Table") || !strings.Contains(infoOut, "Literals:") {
		t.Fatalf("info output missing Block Table or Literals:\n%s", infoOut)
	}

	// 6. Full grep across brain block, boundary split, and pure literal
	g1 := run("grep", "E2E_BRAIN_TOKEN", "-i", v2Crom, "-c", brainV1)
	if !strings.Contains(g1, "Ocorrências encontradas:") || strings.Contains(g1, "Ocorrências encontradas: 0") {
		t.Fatalf("grep did not find E2E_BRAIN_TOKEN:\n%s", g1)
	}
	g2 := run("grep", "CROSS_BNDRY_MATCH", "-i", v2Crom, "-c", brainV1)
	if !strings.Contains(g2, "Ocorrências encontradas: 1") {
		t.Fatalf("grep did not find boundary-spanning CROSS_BNDRY_MATCH:\n%s", g2)
	}
	g3 := run("grep", "E2E_LITERAL_ONLY_MARKER", "-i", v2Crom, "-c", brainV1)
	if !strings.Contains(g3, "Ocorrências encontradas: 1") {
		t.Fatalf("grep did not find literal E2E_LITERAL_ONLY_MARKER:\n%s", g3)
	}

	// 7. --brain-encrypt (works with brain, fails without brain)
	beCrom := filepath.Join(dir, "be.crom")
	beOut := filepath.Join(dir, "be_out.bin")
	run("pack", "-i", modPath, "-o", beCrom, "-c", brainV1, "--brain-encrypt")
	run("unpack", "-i", beCrom, "-o", beOut, "-c", brainV1)
	run("verify", "--original", modPath, "--restored", beOut)
	runExpectFail("unpack", "-i", beCrom, "-o", filepath.Join(dir, "be_fail.bin"))

	// 8. Custom exact --kdf + --encrypt/--decrypt + wrong password rejection
	customKDF := "argon2id:time=2,memory=16MB,threads=2"
	kdfCrom := filepath.Join(dir, "kdf.crom")
	kdfOut := filepath.Join(dir, "kdf_out.bin")
	run("pack", "-i", modPath, "-o", kdfCrom, "-c", brainV1, "--encrypt", "e2e-pass", "--kdf", customKDF)
	runExpectFail("unpack", "-i", kdfCrom, "-o", kdfOut, "-c", brainV1, "--decrypt", "wrong-pass", "--kdf", customKDF)
	runExpectFail("unpack", "-i", kdfCrom, "-o", kdfOut, "-c", brainV1, "--decrypt", "e2e-pass")
	run("unpack", "-i", kdfCrom, "-o", kdfOut, "-c", brainV1, "--decrypt", "e2e-pass", "--kdf", customKDF)
	run("verify", "--original", modPath, "--restored", kdfOut)

	// 9. Encrypted passthrough streaming (incompressible random data, no brain)
	randData := make([]byte, 256*1024)
	if _, err := rand.Read(randData); err != nil {
		t.Fatal(err)
	}
	randPath := filepath.Join(dir, "rand.bin")
	if err := os.WriteFile(randPath, randData, 0o644); err != nil {
		t.Fatal(err)
	}
	randCrom := filepath.Join(dir, "rand.crom")
	randOut := filepath.Join(dir, "rand_out.bin")
	run("pack", "-i", randPath, "-o", randCrom, "--encrypt", "rand-pass", "--kdf", "legacy")
	run("unpack", "-i", randCrom, "-o", randOut, "--decrypt", "rand-pass")
	run("verify", "--original", randPath, "--restored", randOut)

	// 10. train --update --append-only retrocompatibility with old v1.crom and v2.crom
	corpusV2 := filepath.Join(dir, "corpus_v2")
	if err := os.MkdirAll(corpusV2, 0o755); err != nil {
		t.Fatal(err)
	}
	newData := bytes.Repeat([]byte("EVOLVED_GENERATION_CORPUS_BLOCK_2026!"), 500)
	if err := os.WriteFile(filepath.Join(corpusV2, "extra.bin"), newData, 0o644); err != nil {
		t.Fatal(err)
	}
	brainV2 := filepath.Join(dir, "brain_v2.cromdb")
	run("train", "-i", corpusV2, "-o", brainV2, "--update", brainV1, "--append-only", "-k", "4096", "-s", "2000")

	compatOut := filepath.Join(dir, "v2_compat_out.bin")
	run("unpack", "-i", v2Crom, "-o", compatOut, "-c", brainV2)
	run("verify", "--original", modPath, "--restored", compatOut)
}

func TestE2E_WebAPI_TrainPackUnpackInfo(t *testing.T) {
	srv := httptest.NewServer(newWebHandler(""))
	defer srv.Close()

	// 1. /api/health
	resp, err := http.Get(srv.URL + "/api/health")
	if err != nil {
		t.Fatalf("GET /api/health: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/health status = %d, want 200", resp.StatusCode)
	}

	// 2. /api/train
	payload := bytes.Repeat([]byte("CROMPRESSOR_WEB_API_REAL_PAYLOAD_0123456789\n"), 400)
	trainResp, err := http.Post(srv.URL+"/api/train?chunkSize=1024&maxCodewords=256", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /api/train: %v", err)
	}
	cbBytes, _ := io.ReadAll(trainResp.Body)
	trainResp.Body.Close()
	if trainResp.StatusCode != http.StatusOK || len(cbBytes) == 0 {
		t.Fatalf("/api/train failed: status=%d len=%d", trainResp.StatusCode, len(cbBytes))
	}

	// 3. /api/pack
	packBody, _ := json.Marshal(map[string]string{
		"data":     base64.StdEncoding.EncodeToString(payload),
		"codebook": base64.StdEncoding.EncodeToString(cbBytes),
	})
	packResp, err := http.Post(srv.URL+"/api/pack", "application/json", bytes.NewReader(packBody))
	if err != nil {
		t.Fatalf("POST /api/pack: %v", err)
	}
	var packRes struct {
		OriginalSize   uint64 `json:"originalSize"`
		CompressedSize uint64 `json:"compressedSize"`
		Crom           string `json:"crom"`
	}
	if err := json.NewDecoder(packResp.Body).Decode(&packRes); err != nil {
		t.Fatalf("decode /api/pack: %v", err)
	}
	packResp.Body.Close()
	if packResp.StatusCode != http.StatusOK || packRes.CompressedSize == 0 {
		t.Fatalf("/api/pack unexpected response: status=%d %+v", packResp.StatusCode, packRes)
	}
	cromBytes, err := base64.StdEncoding.DecodeString(packRes.Crom)
	if err != nil {
		t.Fatalf("decode crom base64: %v", err)
	}

	// 4. /api/info
	infoResp, err := http.Post(srv.URL+"/api/info", "application/octet-stream", bytes.NewReader(cromBytes))
	if err != nil {
		t.Fatalf("POST /api/info: %v", err)
	}
	var infoRes map[string]any
	if err := json.NewDecoder(infoResp.Body).Decode(&infoRes); err != nil {
		t.Fatalf("decode /api/info: %v", err)
	}
	infoResp.Body.Close()
	if infoResp.StatusCode != http.StatusOK || uint64(infoRes["originalSize"].(float64)) != uint64(len(payload)) {
		t.Fatalf("/api/info mismatch: %+v", infoRes)
	}

	// 5. /api/unpack
	unpackBody, _ := json.Marshal(map[string]string{
		"crom":     packRes.Crom,
		"codebook": base64.StdEncoding.EncodeToString(cbBytes),
	})
	unpackResp, err := http.Post(srv.URL+"/api/unpack", "application/json", bytes.NewReader(unpackBody))
	if err != nil {
		t.Fatalf("POST /api/unpack: %v", err)
	}
	var unpackRes struct {
		Size   int    `json:"size"`
		SHA256 string `json:"sha256"`
		Data   string `json:"data"`
	}
	if err := json.NewDecoder(unpackResp.Body).Decode(&unpackRes); err != nil {
		t.Fatalf("decode /api/unpack: %v", err)
	}
	unpackResp.Body.Close()

	wantSum := sha256.Sum256(payload)
	if unpackRes.SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("/api/unpack SHA256 mismatch: got %s, want %x", unpackRes.SHA256, wantSum)
	}
	restored, _ := base64.StdEncoding.DecodeString(unpackRes.Data)
	if !bytes.Equal(restored, payload) {
		t.Fatalf("/api/unpack bytes mismatch")
	}
}

func TestE2E_WASMBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping WASM build test in -short mode")
	}
	outWasm := filepath.Join(t.TempDir(), "crompressor.wasm")
	cmd := exec.Command("go", "build", "-o", outWasm, "../crompressor-wasm")
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("WASM build failed: %v\n%s", err, string(out))
	}
	if st, err := os.Stat(outWasm); err != nil || st.Size() == 0 {
		t.Fatalf("WASM output invalid: %v", err)
	}
}
