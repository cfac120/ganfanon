package certreason_test

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/certreason"
	"github.com/stretchr/testify/assert"
)

func TestMap(t *testing.T) {
	tests := []struct {
		reason string
		want   string
	}{
		{"certificate revoked", certreason.CodeCertificateRevoked},
		{"CERTIFICATE EXPIRED", certreason.CodeCertExpired},
		{"certificate not yet valid", certreason.CodeCertNotYetValid},
		{"signature verification failed", certreason.CodeSignatureInvalid},
		{"unknown reason", certreason.CodeOther},
		{"", certreason.CodeOther},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, certreason.Map(tt.reason), tt.reason)
	}
}

func TestMessage(t *testing.T) {
	tests := []struct {
		code string
		want string
	}{
		{certreason.CodeCertificateRevoked, "certificate has been revoked"},
		{certreason.CodeCertExpired, "certificate has expired"},
		{certreason.CodeCertNotYetValid, "certificate is not yet valid"},
		{certreason.CodeSignatureInvalid, "signature verification failed"},
		{certreason.CodeOther, "verification failed"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, certreason.Message(tt.code), tt.code)
	}
}
