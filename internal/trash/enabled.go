//go:build !notrash

package trash

// disabled is true only in the mutation build (-tags notrash), which CI uses to prove the
// no-loss property test fails without safety copies.
const disabled = false
