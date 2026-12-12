// Command upx-sign signs a UPX-packed Piglet Binary with the manifest of the
// signed, unpacked build it came from.
//
// The Piglet signature covers the executable bytes and lives in a trailer at
// EOF, so it cannot survive packing: UPX compresses those bytes and appends
// its own trailer after the copied overlay. Pack first, then sign the packed
// bytes with the original manifest and key.
package main

import (
	"crypto/ed25519"
	"fmt"
	"os"

	"github.com/MichaelKinsy/PiG/coding/piglet/signature"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: upx-sign <signed-original> <packed-file> <key>")
		os.Exit(2)
	}
	original, packed, keyPath := os.Args[1], os.Args[2], os.Args[3]
	status, err := signature.Check(original, signature.Policy{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "read manifest from %s: %v\n", original, err)
		os.Exit(1)
	}
	if !status.Signed {
		fmt.Fprintf(os.Stderr, "%s carries no Piglet signature; build it with --sign-key\n", original)
		os.Exit(1)
	}
	key, err := signature.ReadPrivateKey(keyPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read key: %v\n", err)
		os.Exit(1)
	}
	public, ok := key.Public().(ed25519.PublicKey)
	if !ok || signature.KeyID(public) != status.KeyID {
		fmt.Fprintf(os.Stderr, "key %s does not match the signer %s named by %s\n", keyPath, status.KeyID, original)
		os.Exit(1)
	}
	signed, err := signature.Sign(packed, status.Manifest, key)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sign %s: %v\n", packed, err)
		os.Exit(1)
	}
	fmt.Printf("signed packed binary with %s over %d bytes\n", signed.Signer.KeyID, signed.Executable.Size)
}
