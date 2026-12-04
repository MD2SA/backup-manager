package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/MD2SA/backup-manager/internal/storage/sftp"
	"golang.org/x/crypto/ssh"
)

func runSFTPHostKey(args []string) {
	fs := flag.NewFlagSet("sftp-hostkey", flag.ExitOnError)
	timeout := fs.Duration("timeout", 15*time.Second, "how long to wait for the server")
	_ = fs.Parse(args)

	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: backup-manager sftp-hostkey HOST[:PORT]")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	key, err := sftp.FetchHostKey(ctx, fs.Arg(0), *timeout)
	if err != nil {
		fatal("Could not read the host key: %v", err)
	}

	fmt.Printf("fingerprint: %s\n", ssh.FingerprintSHA256(key))
	fmt.Printf("host_key:    %s\n", strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
	fmt.Fprintln(os.Stderr, "Verify the fingerprint with the server administrator before saving host_key.")
}
