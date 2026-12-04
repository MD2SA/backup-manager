package sftp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	pksftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// testServer is an in-process SSH server that serves the SFTP subsystem from a
// real directory. It needs no Docker, so it runs in the fast suite.
type testServer struct {
	addr      string
	hostKey   ssh.PublicKey
	clientKey string
	root      string
	close     func()
}

func newTestKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv, string(pem.EncodeToMemory(block))
}

func startTestServer(t *testing.T) *testServer {
	t.Helper()
	root := t.TempDir()

	_, hostPriv, _ := newTestKeyPair(t)
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	clientPub, _, clientPEM := newTestKeyPair(t)
	allowed, err := ssh.NewPublicKey(clientPub)
	if err != nil {
		t.Fatal(err)
	}

	config := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), allowed.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("unknown public key")
		},
	}
	config.AddHostKey(hostSigner)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	done := make(chan struct{})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				serveConn(conn, config, root)
			}()
		}
	}()

	server := &testServer{
		addr:      listener.Addr().String(),
		hostKey:   hostSigner.PublicKey(),
		clientKey: clientPEM,
		root:      root,
	}
	server.close = func() {
		close(done)
		_ = listener.Close()
		wg.Wait()
	}
	t.Cleanup(server.close)
	return server
}

func serveConn(conn net.Conn, config *ssh.ServerConfig, root string) {
	defer func() { _ = conn.Close() }()
	sconn, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	defer func() { _ = sconn.Close() }()
	go ssh.DiscardRequests(reqs)

	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported channel")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range requests {
				if req.Type == "subsystem" && len(req.Payload) >= 4 {
					length := binary.BigEndian.Uint32(req.Payload[:4])
					if int(length)+4 == len(req.Payload) && string(req.Payload[4:]) == "sftp" {
						_ = req.Reply(true, nil)
						go serveSFTP(channel, root)
						continue
					}
				}
				_ = req.Reply(false, nil)
			}
		}()
	}
}

func serveSFTP(channel ssh.Channel, root string) {
	server, err := pksftp.NewServer(channel, pksftp.WithServerWorkingDirectory(root))
	if err != nil {
		_ = channel.Close()
		return
	}
	_ = server.Serve()
	_ = server.Close()
	_ = channel.Close()
}

// options returns valid provider options pointing at the test server.
func (s *testServer) options(t *testing.T) Options {
	t.Helper()
	host, port, err := net.SplitHostPort(s.addr)
	if err != nil {
		t.Fatal(err)
	}
	portNumber := 0
	for _, c := range port {
		portNumber = portNumber*10 + int(c-'0')
	}
	return Options{
		Host:       host,
		Port:       portNumber,
		User:       "backup",
		PrivateKey: s.clientKey,
		HostKey:    string(ssh.MarshalAuthorizedKey(s.hostKey)),
		BasePath:   s.root,
		Timeout:    5 * time.Second,
	}
}

func newProvider(t *testing.T, s *testServer) *Provider {
	t.Helper()
	p, err := New(s.options(t))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p
}

func TestUploadDownloadRoundTrip(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)
	ctx := context.Background()

	payload := []byte("backup payload")
	if err := p.Upload(ctx, "profile-a/backup.sql.gz", bytes.NewReader(payload)); err != nil {
		t.Fatalf("Upload: %v", err)
	}

	reader, err := p.Download(ctx, "profile-a/backup.sql.gz")
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	got, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatalf("read download: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("downloaded %q, want %q", got, payload)
	}

	onDisk, err := os.ReadFile(filepath.Join(server.root, "profile-a", "backup.sql.gz"))
	if err != nil {
		t.Fatalf("object not on server: %v", err)
	}
	if !bytes.Equal(onDisk, payload) {
		t.Fatalf("server copy differs")
	}
}

func TestExistsAndDeleteSemantics(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)
	ctx := context.Background()

	exists, err := p.Exists(ctx, "missing/file")
	if err != nil {
		t.Fatalf("Exists on missing object returned error: %v", err)
	}
	if exists {
		t.Fatal("missing object reported as existing")
	}

	if err := p.Upload(ctx, "dir/file", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	exists, err = p.Exists(ctx, "dir/file")
	if err != nil || !exists {
		t.Fatalf("Exists = %v, %v; want true, nil", exists, err)
	}

	if err := p.Delete(ctx, "dir/file"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	exists, err = p.Exists(ctx, "dir/file")
	if err != nil || exists {
		t.Fatalf("after delete Exists = %v, %v; want false, nil", exists, err)
	}
}

func TestDownloadMissingObjectIsNotExist(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)

	_, err := p.Download(context.Background(), "nope/file")
	if err == nil || !os.IsNotExist(err) {
		t.Fatalf("Download missing object: err=%v, want not-exist", err)
	}
}

func TestUploadLeavesNoPartialObjectOnFailure(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)

	failing := io.MultiReader(strings.NewReader("partial"), errReader{})
	if err := p.Upload(context.Background(), "profile/object", failing); err == nil {
		t.Fatal("expected upload error")
	}

	exists, err := p.Exists(context.Background(), "profile/object")
	if err != nil || exists {
		t.Fatalf("final key should not exist after failed upload: exists=%v err=%v", exists, err)
	}
	entries, err := os.ReadDir(filepath.Join(server.root, "profile"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), tempPrefix) {
			t.Fatalf("temporary object left behind: %s", entry.Name())
		}
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("source failed") }

func TestUploadOverwritesExistingObject(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)
	ctx := context.Background()

	if err := p.Upload(ctx, "dir/object", strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "dir/object", strings.NewReader("second")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	reader, err := p.Download(ctx, "dir/object")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(reader)
	_ = reader.Close()
	if string(got) != "second" {
		t.Fatalf("object = %q, want second", got)
	}
}

func TestListAndListRecursive(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)
	ctx := context.Background()

	for _, key := range []string{
		"meta/profile-a/metadata-1.dump.age",
		"meta/profile-a/metadata-2.dump.age",
		"meta/profile-b/metadata-3.dump.age",
		"profile-a/backup.sql.gz",
	} {
		if err := p.Upload(ctx, key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}

	shallow, err := p.List(ctx, "meta/")
	if err != nil {
		t.Fatal(err)
	}
	if len(shallow) != 0 {
		t.Fatalf("List(meta/) = %v, want no direct files", shallow)
	}

	recursive, err := p.ListRecursive(ctx, "meta/")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"meta/profile-a/metadata-1.dump.age",
		"meta/profile-a/metadata-2.dump.age",
		"meta/profile-b/metadata-3.dump.age",
	}
	if strings.Join(recursive, ",") != strings.Join(want, ",") {
		t.Fatalf("ListRecursive(meta/) = %v, want %v", recursive, want)
	}

	direct, err := p.List(ctx, "profile-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(direct) != 1 || direct[0] != "profile-a/backup.sql.gz" {
		t.Fatalf("List(profile-a) = %v", direct)
	}
}

func TestListMissingDirectoryIsEmpty(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)
	ctx := context.Background()

	keys, err := p.List(ctx, "never-created")
	if err != nil || len(keys) != 0 {
		t.Fatalf("List missing = %v, %v", keys, err)
	}
	keys, err = p.ListRecursive(ctx, "never-created")
	if err != nil || len(keys) != 0 {
		t.Fatalf("ListRecursive missing = %v, %v", keys, err)
	}
}

func TestListIgnoresInFlightUploads(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)
	ctx := context.Background()

	if err := os.MkdirAll(filepath.Join(server.root, "profile"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(server.root, "profile", tempPrefix+"abc"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	keys, err := p.List(ctx, "profile")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("in-flight upload listed as object: %v", keys)
	}
}

func TestPathTraversalRejected(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)

	if err := p.Upload(context.Background(), "../escape", strings.NewReader("x")); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
	if _, err := p.Exists(context.Background(), "a/../../b"); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
}

func TestHostKeyMismatchIsRejected(t *testing.T) {
	server := startTestServer(t)
	options := server.options(t)
	_, otherPriv, _ := newTestKeyPair(t)
	otherSigner, err := ssh.NewSignerFromKey(otherPriv)
	if err != nil {
		t.Fatal(err)
	}
	options.HostKey = string(ssh.MarshalAuthorizedKey(otherSigner.PublicKey()))

	p, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Exists(context.Background(), "anything")
	if err == nil || !strings.Contains(err.Error(), "does not match the pinned host_key") {
		t.Fatalf("expected host key mismatch, got %v", err)
	}
}

func TestWrongPrivateKeyIsRejected(t *testing.T) {
	server := startTestServer(t)
	options := server.options(t)
	_, _, wrongPEM := newTestKeyPair(t)
	options.PrivateKey = wrongPEM

	p, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exists(context.Background(), "anything"); err == nil {
		t.Fatal("expected authentication failure with an unauthorized key")
	}
}

func TestFetchHostKeyReturnsPinnableKey(t *testing.T) {
	server := startTestServer(t)

	key, err := FetchHostKey(context.Background(), server.addr, 5*time.Second)
	if err != nil {
		t.Fatalf("FetchHostKey: %v", err)
	}
	if !bytes.Equal(key.Marshal(), server.hostKey.Marshal()) {
		t.Fatal("fetched host key does not match the server")
	}
}

func TestContextCancellationStopsOperation(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Upload(ctx, "profile/object", strings.NewReader("x")); err == nil {
		t.Fatal("expected cancelled context to fail the upload")
	}
}

func TestNewValidatesOptions(t *testing.T) {
	cases := map[string]Options{
		"missing host":      {User: "u", PrivateKey: "x", HostKey: "x"},
		"missing user":      {Host: "h", PrivateKey: "x", HostKey: "x"},
		"bad private key":   {Host: "h", User: "u", PrivateKey: "not a key", HostKey: "x"},
		"bad host key":      {Host: "h", User: "u", PrivateKey: "not a key", HostKey: "not a key"},
		"traversal base":    {Host: "h", User: "u", PrivateKey: "x", HostKey: "x", BasePath: "/a/../../b"},
		"port out of range": {Host: "h", User: "u", PrivateKey: "x", HostKey: "x", Port: 70000},
	}
	for name, opts := range cases {
		if _, err := New(opts); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestSessionCloseIsIdempotent(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)
	s, err := p.open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.close()
	s.close()
}

func TestLargeObjectRoundTrip(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)
	ctx := context.Background()

	payload := make([]byte, 5<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "big/object", bytes.NewReader(payload)); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	reader, err := p.Download(ctx, "big/object")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("large object corrupted: got %d bytes, want %d", len(got), len(payload))
	}
}

func TestDeleteMissingObjectIsNotExist(t *testing.T) {
	server := startTestServer(t)
	p := newProvider(t, server)

	err := p.Delete(context.Background(), "never/existed")
	if err == nil || !os.IsNotExist(err) {
		t.Fatalf("Delete missing object: err=%v, want not-exist", err)
	}
}
