// Package hash computes the identities the program compares: git blob ids, sha256, and
// line-ending-normalised hashes.
package hash

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
)

// BlobOID is git's blob id: sha1("blob <len>\x00" + b), hex.
func BlobOID(b []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// SHA256 hashes a stream.
func SHA256(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// SHA256Bytes hashes bytes.
func SHA256Bytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// NormText is sha256 of b with CRLF turned into LF.
func NormText(b []byte) string { return SHA256Bytes(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))) }

// EOLStyle classifies line endings: "lf", "crlf", "mixed" or "none".
func EOLStyle(b []byte) string {
	crlf := bytes.Count(b, []byte("\r\n"))
	lf := bytes.Count(b, []byte("\n")) - crlf
	switch {
	case crlf == 0 && lf == 0:
		return "none"
	case crlf > 0 && lf > 0:
		return "mixed"
	case crlf > 0:
		return "crlf"
	default:
		return "lf"
	}
}

// ToEOL converts b to style "lf" or "crlf"; any other style returns b unchanged.
func ToEOL(b []byte, style string) []byte {
	lf := bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	switch style {
	case "lf":
		return lf
	case "crlf":
		return bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))
	default:
		return b
	}
}
