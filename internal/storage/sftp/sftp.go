// Package sftp implements a storage provider backed by an SFTP server. Each
// operation opens its own SSH session, so no connection state survives a call.
// The server is authenticated with a pinned host key and the client with a
// private key; password authentication is not supported.
package sftp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	defaultPort    = 22
	defaultTimeout = 30 * time.Second
	tempPrefix     = ".upload-"
)

// Options describes an SFTP storage destination.
type Options struct {
	Host string
	// Port defaults to 22 when zero.
	Port int
	User string
	// PrivateKey is an unencrypted OpenSSH or PEM private key.
	PrivateKey string
	// HostKey is the server's public key in authorized_keys format, for
	// example "ssh-ed25519 AAAA...". Connections fail when the server presents
	// any other key.
	HostKey string
	// BasePath is the remote root for every object. Relative paths resolve from
	// the login directory and default to ".".
	BasePath string
	// Timeout bounds connecting and authenticating. Defaults to 30 seconds.
	Timeout time.Duration
}

// Validate checks the fields and parses the keys without opening a connection.
func (o Options) Validate() error {
	var problems []string
	if strings.TrimSpace(o.Host) == "" {
		problems = append(problems, "host is required")
	}
	if strings.TrimSpace(o.User) == "" {
		problems = append(problems, "user is required")
	}
	if o.Port < 0 || o.Port > 65535 {
		problems = append(problems, "port must be between 1 and 65535")
	}
	if strings.TrimSpace(o.PrivateKey) == "" {
		problems = append(problems, "private_key is required")
	} else if _, err := ssh.ParsePrivateKey([]byte(o.PrivateKey)); err != nil {
		problems = append(problems, fmt.Sprintf("private_key is not a valid unencrypted private key: %v", err))
	}
	if strings.TrimSpace(o.HostKey) == "" {
		problems = append(problems, "host_key is required")
	} else if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(o.HostKey)); err != nil {
		problems = append(problems, "host_key must be a public key in authorized_keys format, for example ssh-ed25519 AAAA...")
	}
	if o.BasePath != "" {
		if err := checkSegments(o.BasePath); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(problems) > 0 {
		return errors.New("invalid sftp options: " + strings.Join(problems, "; "))
	}
	return nil
}

// Provider stores objects on an SFTP server.
type Provider struct {
	addr    string
	user    string
	signer  ssh.Signer
	hostKey ssh.PublicKey
	timeout time.Duration
	root    string
	// prefix is root with a trailing slash, or empty when root is the login
	// directory. It is used to turn walked paths back into provider keys.
	prefix string
}

// New validates the options and returns a provider. It does not connect.
func New(opts Options) (*Provider, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}

	signer, err := ssh.ParsePrivateKey([]byte(opts.PrivateKey))
	if err != nil {
		return nil, fmt.Errorf("sftp private_key: %w", err)
	}
	hostKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(opts.HostKey))
	if err != nil {
		return nil, fmt.Errorf("sftp host_key: %w", err)
	}

	port := opts.Port
	if port == 0 {
		port = defaultPort
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	root := strings.TrimSpace(opts.BasePath)
	if root == "" {
		root = "."
	}
	prefix := ""
	switch root {
	case ".", "":
	case "/":
		prefix = "/"
	default:
		prefix = strings.TrimSuffix(root, "/") + "/"
	}

	return &Provider{
		addr:    net.JoinHostPort(opts.Host, strconv.Itoa(port)),
		user:    opts.User,
		signer:  signer,
		hostKey: hostKey,
		timeout: timeout,
		root:    root,
		prefix:  prefix,
	}, nil
}

func (p *Provider) Name() string { return "sftp" }

// session is one SSH connection with an SFTP subsystem on top of it.
type session struct {
	ssh    *ssh.Client
	client *sftp.Client
	once   sync.Once
	stop   func() bool
}

func (s *session) close() {
	s.once.Do(func() {
		if s.stop != nil {
			s.stop()
		}
		_ = s.client.Close()
		_ = s.ssh.Close()
	})
}

// open connects, authenticates and starts SFTP. Cancelling ctx closes the
// session, which unblocks any operation in progress.
func (p *Provider) open(ctx context.Context) (*session, error) {
	dialer := net.Dialer{Timeout: p.timeout}
	conn, err := dialer.DialContext(ctx, "tcp", p.addr)
	if err != nil {
		return nil, fmt.Errorf("sftp connect %s: %w", p.addr, err)
	}

	clientConfig := &ssh.ClientConfig{
		User:            p.user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(p.signer)},
		HostKeyCallback: p.hostKeyCallback(),
		Timeout:         p.timeout,
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, p.addr, clientConfig)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("sftp handshake with %s: %w", p.addr, err)
	}
	sshClient := ssh.NewClient(sshConn, chans, reqs)

	client, err := sftp.NewClient(sshClient)
	if err != nil {
		_ = sshClient.Close()
		return nil, fmt.Errorf("sftp subsystem on %s: %w", p.addr, err)
	}

	s := &session{ssh: sshClient, client: client}
	s.stop = context.AfterFunc(ctx, s.close)
	return s, nil
}

func (p *Provider) hostKeyCallback() ssh.HostKeyCallback {
	pinned := ssh.FixedHostKey(p.hostKey)
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if err := pinned(hostname, remote, key); err != nil {
			return fmt.Errorf("sftp host key for %s does not match the pinned host_key (server presented %s): %w",
				hostname, ssh.FingerprintSHA256(key), err)
		}
		return nil
	}
}

// with runs fn on a short-lived session.
func (p *Provider) with(ctx context.Context, fn func(*sftp.Client) error) error {
	s, err := p.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	return fn(s.client)
}

// remote maps a provider key to a remote path under the base path.
func (p *Provider) remote(key string) (string, error) {
	if err := checkSegments(key); err != nil {
		return "", err
	}
	return path.Join(p.root, key), nil
}

// key maps a remote path back to a provider key.
func (p *Provider) key(full string) string {
	if p.prefix == "" {
		return full
	}
	return strings.TrimPrefix(full, p.prefix)
}

// checkSegments rejects keys that would leave the base path.
func checkSegments(key string) error {
	for _, segment := range strings.Split(key, "/") {
		if segment == ".." {
			return fmt.Errorf("sftp path %q must not contain \"..\"", key)
		}
	}
	return nil
}

func (p *Provider) Upload(ctx context.Context, key string, reader io.Reader) error {
	dst, err := p.remote(key)
	if err != nil {
		return err
	}
	dir := path.Dir(dst)

	return p.with(ctx, func(c *sftp.Client) error {
		if err := c.MkdirAll(dir); err != nil {
			return fmt.Errorf("create remote directory %s: %w", dir, err)
		}

		// Write to a temporary name and rename it into place, so an interrupted
		// upload never leaves a partial object under its final key.
		tmp := path.Join(dir, tempPrefix+randomHex())
		f, err := c.Create(tmp)
		if err != nil {
			return fmt.Errorf("create %s: %w", tmp, err)
		}
		_, copyErr := f.ReadFrom(contextReader{ctx: ctx, r: reader})
		if closeErr := f.Close(); copyErr == nil {
			copyErr = closeErr
		}
		if copyErr != nil {
			_ = c.Remove(tmp)
			return fmt.Errorf("upload %s: %w", key, copyErr)
		}

		if err := commitRename(c, tmp, dst); err != nil {
			_ = c.Remove(tmp)
			return fmt.Errorf("commit %s: %w", key, err)
		}
		return nil
	})
}

// commitRename moves tmp to dst. It prefers the OpenSSH posix-rename extension,
// which replaces an existing file atomically. Servers without the extension
// fall back to a plain rename, which fails if dst exists; in that case the old
// object is removed first. Keys are unique per backup, so this only matters for
// explicit overwrites.
func commitRename(c *sftp.Client, tmp, dst string) error {
	if err := c.PosixRename(tmp, dst); err == nil {
		return nil
	}
	renameErr := c.Rename(tmp, dst)
	if renameErr == nil {
		return nil
	}
	if _, statErr := c.Stat(dst); statErr != nil {
		return renameErr
	}
	if err := c.Remove(dst); err != nil {
		return fmt.Errorf("replace existing object: %w", err)
	}
	return c.Rename(tmp, dst)
}

func (p *Provider) Download(ctx context.Context, key string) (io.ReadCloser, error) {
	name, err := p.remote(key)
	if err != nil {
		return nil, err
	}
	s, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	f, err := s.client.Open(name)
	if err != nil {
		s.close()
		return nil, err
	}
	return &downloadReader{File: f, session: s}, nil
}

// downloadReader keeps the session open until the caller closes the object.
type downloadReader struct {
	*sftp.File
	session *session
}

func (d *downloadReader) Close() error {
	err := d.File.Close()
	d.session.close()
	return err
}

func (p *Provider) Delete(ctx context.Context, key string) error {
	name, err := p.remote(key)
	if err != nil {
		return err
	}
	return p.with(ctx, func(c *sftp.Client) error {
		return c.Remove(name)
	})
}

func (p *Provider) Exists(ctx context.Context, key string) (bool, error) {
	name, err := p.remote(key)
	if err != nil {
		return false, err
	}
	exists := false
	err = p.with(ctx, func(c *sftp.Client) error {
		_, statErr := c.Stat(name)
		if statErr == nil {
			exists = true
			return nil
		}
		if os.IsNotExist(statErr) {
			return nil
		}
		return statErr
	})
	return exists, err
}

// List returns the files directly under prefix. Missing directories are empty.
func (p *Provider) List(ctx context.Context, prefix string) ([]string, error) {
	dir, err := p.remote(prefix)
	if err != nil {
		return nil, err
	}
	var keys []string
	err = p.with(ctx, func(c *sftp.Client) error {
		entries, readErr := c.ReadDir(dir)
		if readErr != nil {
			if os.IsNotExist(readErr) {
				return nil
			}
			return readErr
		}
		for _, entry := range entries {
			if entry.IsDir() || strings.HasPrefix(entry.Name(), tempPrefix) {
				continue
			}
			keys = append(keys, path.Join(prefix, entry.Name()))
		}
		return nil
	})
	sort.Strings(keys)
	return keys, err
}

// ListRecursive returns every file under prefix, including nested directories.
// Metadata recovery relies on it because snapshots live in per-profile folders.
func (p *Provider) ListRecursive(ctx context.Context, prefix string) ([]string, error) {
	dir, err := p.remote(prefix)
	if err != nil {
		return nil, err
	}
	var keys []string
	err = p.with(ctx, func(c *sftp.Client) error {
		walker := c.Walk(dir)
		for walker.Step() {
			if walkErr := walker.Err(); walkErr != nil {
				if os.IsNotExist(walkErr) {
					continue
				}
				return walkErr
			}
			info := walker.Stat()
			if info.IsDir() || strings.HasPrefix(path.Base(walker.Path()), tempPrefix) {
				continue
			}
			keys = append(keys, p.key(walker.Path()))
		}
		return nil
	})
	sort.Strings(keys)
	return keys, err
}

// FetchHostKey connects to addr only to read the server's host key. It does
// not authenticate. Operators use it to fill in host_key before saving a
// provider.
func FetchHostKey(ctx context.Context, addr string, timeout time.Duration) (ssh.PublicKey, error) {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, strconv.Itoa(defaultPort))
	}

	var captured ssh.PublicKey
	config := &ssh.ClientConfig{
		User: "backup-manager",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			captured = key
			return nil
		},
		Timeout: timeout,
	}
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", addr, err)
	}
	// Authentication is expected to fail; the host key is captured before it.
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, config)
	if sshConn != nil {
		_ = sshConn.Close()
		go ssh.DiscardRequests(reqs)
		go func() {
			for ch := range chans {
				_ = ch.Reject(ssh.Prohibited, "")
			}
		}()
	}
	if captured == nil {
		if err == nil {
			err = errors.New("no host key received")
		}
		return nil, fmt.Errorf("read host key from %s: %w", addr, err)
	}
	return captured, nil
}

func randomHex() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}

// contextReader stops reading as soon as the context is cancelled.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
