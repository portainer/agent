package crypto

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"os"
	"testing"

	"github.com/portainer/agent"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/require"
)

func generateKeyAndSignature(t *testing.T, message string) (hexKey, b64Sig string, privKey *ecdsa.PrivateKey) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	pubKeyDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	hexKey = hex.EncodeToString(pubKeyDER)

	return hexKey, signWith(t, key, message), key
}

func signWith(t *testing.T, key *ecdsa.PrivateKey, message string) string {
	t.Helper()

	digest := md5.New()
	digest.Write([]byte(message))
	hash := digest.Sum(nil)

	r, s, err := ecdsa.Sign(rand.Reader, key, hash)
	require.NoError(t, err)

	keySize := key.Params().BitSize / 8
	sig := append(r.FillBytes(make([]byte, keySize)), s.FillBytes(make([]byte, keySize))...)

	return base64.RawStdEncoding.EncodeToString(sig)
}

func TestIsAssociated_NoSecretOrKey(t *testing.T) {
	t.Parallel()

	svc := NewECDSAService("")
	require.False(t, svc.IsAssociated())
}

func TestIsAssociated_WithSecret(t *testing.T) {
	t.Parallel()

	svc := NewECDSAService("mysecret")
	require.True(t, svc.IsAssociated())
}

func TestIsAssociated_AfterSuccessfulVerify(t *testing.T) {
	t.Parallel()

	hexKey, b64Sig, _ := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
	svc := NewECDSAService("")

	require.False(t, svc.IsAssociated())

	valid, err := svc.VerifySignature(b64Sig, hexKey)
	require.NoError(t, err)
	require.True(t, valid)

	require.True(t, svc.IsAssociated())
}

func TestVerifySignature_Valid(t *testing.T) {
	t.Parallel()

	hexKey, b64Sig, _ := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
	svc := NewECDSAService("")

	valid, err := svc.VerifySignature(b64Sig, hexKey)
	require.NoError(t, err)
	require.True(t, valid)
}

func TestVerifySignature_WithSecret(t *testing.T) {
	t.Parallel()

	secret := "custom-secret"
	hexKey, b64Sig, _ := generateKeyAndSignature(t, secret)
	svc := NewECDSAService(secret)

	valid, err := svc.VerifySignature(b64Sig, hexKey)
	require.NoError(t, err)
	require.True(t, valid)
}

func TestVerifySignature_WrongMessage(t *testing.T) {
	t.Parallel()

	hexKey, b64Sig, _ := generateKeyAndSignature(t, "wrong-message")
	svc := NewECDSAService("")

	valid, err := svc.VerifySignature(b64Sig, hexKey)
	require.NoError(t, err)
	require.False(t, valid)
}

func TestVerifySignature_InvalidBase64Signature(t *testing.T) {
	t.Parallel()

	hexKey, _, _ := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
	svc := NewECDSAService("")

	_, err := svc.VerifySignature("not-valid-base64!!!", hexKey)
	require.Error(t, err)
}

func TestVerifySignature_InvalidHexKey(t *testing.T) {
	t.Parallel()

	_, b64Sig, _ := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
	svc := NewECDSAService("")

	_, err := svc.VerifySignature(b64Sig, "not-valid-hex!!!")
	require.Error(t, err)
}

func TestGenerateCertsForHost(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	svc := TLSService{}
	err := svc.GenerateCertsForHost("127.0.0.1")
	require.NoError(t, err)

	certPEM, err := os.ReadFile(filesystem.JoinPaths(dir, agent.TLSCertPath))
	require.NoError(t, err)

	keyPEM, err := os.ReadFile(filesystem.JoinPaths(dir, agent.TLSKeyPath))
	require.NoError(t, err)

	_, err = tls.X509KeyPair(certPEM, keyPEM)
	require.NoError(t, err)

	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block)

	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	require.Contains(t, cert.DNSNames, "localhost")
	require.Equal(t, "127.0.0.1", cert.IPAddresses[0].String())
	require.Equal(t, x509.KeyUsageDigitalSignature, cert.KeyUsage)

	pubKey, ok := cert.PublicKey.(*ecdsa.PublicKey)
	require.True(t, ok)
	require.Equal(t, elliptic.P384(), pubKey.Curve)
}

func TestPublicKey_PinnedWithoutSecret(t *testing.T) {
	t.Parallel()

	trustedKey, trustedSig, trusted := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
	otherKey, _, _ := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
	svc := NewECDSAService("")

	valid, err := svc.VerifySignature(trustedSig, trustedKey)
	require.NoError(t, err)
	require.True(t, valid)

	// Once a key is pinned, the key sent with a request doesn't change it.
	key, err := svc.PublicKey(otherKey)
	require.NoError(t, err)
	require.True(t, key.Equal(&trusted.PublicKey))
}

func TestPublicKey_SentKeyWithSecret(t *testing.T) {
	t.Parallel()

	sentKey, _, sent := generateKeyAndSignature(t, "mysecret")
	svc := NewECDSAService("mysecret")

	key, err := svc.PublicKey(sentKey)
	require.NoError(t, err)
	require.True(t, key.Equal(&sent.PublicKey))
}

func TestPublicKey_DoesNotPin(t *testing.T) {
	t.Parallel()

	sentKey, _, sent := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
	svc := NewECDSAService("")

	key, err := svc.PublicKey(sentKey)
	require.NoError(t, err)
	require.True(t, key.Equal(&sent.PublicKey))
	require.False(t, svc.IsAssociated())
}

func TestVerifySignature_PinsOnlyValidKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		firstSigValid      bool
		wantSecondAccepted bool
	}{
		{
			name:               "invalid first signature does not pin its key",
			firstSigValid:      false,
			wantSecondAccepted: true,
		},
		{
			name:               "valid first signature pins its key",
			firstSigValid:      true,
			wantSecondAccepted: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			keyA, sigA, _ := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
			keyB, sigB, _ := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
			svc := NewECDSAService("")

			if !tc.firstSigValid {
				sigA = "AAAA"
			}

			valid, err := svc.VerifySignature(sigA, keyA)
			require.NoError(t, err)
			require.Equal(t, tc.firstSigValid, valid)
			require.Equal(t, tc.firstSigValid, svc.IsAssociated())

			valid, err = svc.VerifySignature(sigB, keyB)
			require.NoError(t, err)
			require.Equal(t, tc.wantSecondAccepted, valid)
		})
	}
}

func TestVerifySignature_NonECDSAKey(t *testing.T) {
	t.Parallel()

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	der, err := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	require.NoError(t, err)

	svc := NewECDSAService("")

	_, err = svc.VerifySignature("AAAA", hex.EncodeToString(der))
	require.ErrorIs(t, err, errNotECDSAKey)
}

// After a restart, a foreign key that reaches the agent first signs the
// constant message. With a secret, it is rejected and Portainer keeps access.
func TestVerifySignature_AfterRestart(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                  string
		secret                string
		wantForeignAccepted   bool
		wantPortainerAccepted bool
	}{
		{
			name:                  "with a secret the foreign key is rejected",
			secret:                "per-install-secret",
			wantForeignAccepted:   false,
			wantPortainerAccepted: true,
		},
		{
			// Without a secret, a restarted agent trusts the first valid key
			// again. This is the residual risk for agents deployed without
			// AGENT_SECRET.
			name:                  "without a secret the first valid key is pinned",
			secret:                "",
			wantForeignAccepted:   true,
			wantPortainerAccepted: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			portainerKey, portainerSig, _ := generateKeyAndSignature(t, cmp.Or(tc.secret, agent.PortainerAgentSignatureMessage))
			foreignKey, foreignConstantSig, foreign := generateKeyAndSignature(t, agent.PortainerAgentSignatureMessage)
			foreignGuessSig := signWith(t, foreign, "wrong-secret")

			beforeRestart := NewECDSAService(tc.secret)
			valid, err := beforeRestart.VerifySignature(portainerSig, portainerKey)
			require.NoError(t, err)
			require.True(t, valid)

			afterRestart := NewECDSAService(tc.secret)

			valid, err = afterRestart.VerifySignature(foreignConstantSig, foreignKey)
			require.NoError(t, err)
			require.Equal(t, tc.wantForeignAccepted, valid)

			valid, err = afterRestart.VerifySignature(foreignGuessSig, foreignKey)
			require.NoError(t, err)
			require.False(t, valid)

			valid, err = afterRestart.VerifySignature(portainerSig, portainerKey)
			require.NoError(t, err)
			require.Equal(t, tc.wantPortainerAccepted, valid)

			valid, err = afterRestart.VerifySignature(foreignConstantSig, foreignKey)
			require.NoError(t, err)
			require.Equal(t, tc.wantForeignAccepted, valid)
		})
	}
}
