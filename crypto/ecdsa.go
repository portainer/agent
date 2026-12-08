package crypto

import (
	"crypto/ecdsa"
	"crypto/md5"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math/big"
	"sync"

	"github.com/portainer/agent"
)

var errNotECDSAKey = errors.New("the public key is not an ECDSA key")

// ECDSAService is a service used to validate a digital signature.
// An optional secret can be associated to this service
type ECDSAService struct {
	publicKey *ecdsa.PublicKey
	secret    string
	mu        sync.Mutex
}

// NewECDSAService returns a pointer to a ECDSAService.
// An optional secret can be specified
func NewECDSAService(secret string) *ECDSAService {
	return &ECDSAService{
		secret: secret,
	}
}

// IsAssociated tells if the service is associated with a public key
// or if it's secured behind  a secret
func (service *ECDSAService) IsAssociated() bool {
	service.mu.Lock()
	defer service.mu.Unlock()

	return service.publicKey != nil || service.secret != ""
}

// VerifySignature is used to verify a digital signature using a specified public
// key. The public key specified as a parameter must be hexadecimal encoded.
// The public key will be decoded and parsed as DER data. It then decodes the
// signature (base64 encoded) and verifies it against the secret associated to
// the service, or against the default signature if no secret is specified.
// If the service is not using a secret, the first key with a valid signature
// is associated to the service, so that only signatures made with this key
// are considered valid afterwards.
// When a secret is associated to the service, the specified key will be
// decoded and parsed each time.
// NOTE: this could have an impact on performance.
func (service *ECDSAService) VerifySignature(signature, key string) (bool, error) {
	publicKey, err := service.decodeAndParsePublicKey(key)
	if err != nil {
		return false, err
	}

	valid, err := service.decodeAndVerifySignature(signature, publicKey)
	if err != nil || !valid {
		return false, err
	}

	return service.pin(publicKey), nil
}

// PublicKey returns the key VerifySignature checks a signature with: the key
// pinned by the first verified request, or key itself.
func (service *ECDSAService) PublicKey(key string) (*ecdsa.PublicKey, error) {
	return service.decodeAndParsePublicKey(key)
}

func (service *ECDSAService) decodeAndParsePublicKey(key string) (*ecdsa.PublicKey, error) {
	service.mu.Lock()
	pinnedKey := service.publicKey
	service.mu.Unlock()

	if pinnedKey != nil {
		return pinnedKey, nil
	}

	decodedKey, err := hex.DecodeString(key)
	if err != nil {
		return nil, err
	}

	parsedKey, err := x509.ParsePKIXPublicKey(decodedKey)
	if err != nil {
		return nil, err
	}

	publicKey, ok := parsedKey.(*ecdsa.PublicKey)
	if !ok {
		return nil, errNotECDSAKey
	}

	return publicKey, nil
}

// pin associates publicKey with the service when no secret is set and no key
// is pinned yet. It reports whether publicKey is the trusted key.
func (service *ECDSAService) pin(publicKey *ecdsa.PublicKey) bool {
	service.mu.Lock()
	defer service.mu.Unlock()

	if service.secret != "" {
		return true
	}

	if service.publicKey == nil {
		service.publicKey = publicKey
	}

	return service.publicKey.Equal(publicKey)
}

func (service *ECDSAService) decodeAndVerifySignature(signature string, publicKey *ecdsa.PublicKey) (bool, error) {
	decodedSignature, err := base64.RawStdEncoding.DecodeString(signature)
	if err != nil {
		return false, err
	}

	keySize := publicKey.Params().BitSize / 8

	if len(decodedSignature) != 2*keySize {
		return false, nil
	}

	r := big.NewInt(0).SetBytes(decodedSignature[:keySize])
	s := big.NewInt(0).SetBytes(decodedSignature[keySize:])

	validSignature := agent.PortainerAgentSignatureMessage
	if service.secret != "" {
		validSignature = service.secret
	}

	digest := md5.New()
	digest.Write([]byte(validSignature))
	hash := digest.Sum(nil)

	valid := ecdsa.Verify(publicKey, hash, r, s)

	return valid, nil
}
