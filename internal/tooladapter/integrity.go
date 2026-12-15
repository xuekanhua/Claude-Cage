package tooladapter

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

// VerificationMethod identifies the integrity verification mechanism selected
// for a resolved Guest Desktop App artifact.
type VerificationMethod string

const (
	VerifySHA512    VerificationMethod = "sha512"
	VerifySHA256    VerificationMethod = "sha256"
	VerifyGCSCRC32C VerificationMethod = "gcs-crc32c"
	VerifyAPTGPG    VerificationMethod = "apt-gpg"
)

// DesktopArtifactRelease represents a resolved desktop application release
// candidate prior to download and verification.
type DesktopArtifactRelease struct {
	Version   string
	Arch      string
	URL       string
	SHA512    string
	SHA256    string
	GCSCRC32C string
}

var (
	sha256HexPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	sha512HexPattern = regexp.MustCompile(`^[0-9a-fA-F]{128}$`)
)

// VerifyArtifactPlan validates that rel's URL and digest satisfy this adapter's
// AllowedHTTPSHosts, AllowedURLPrefixes, and IntegrityPolicy, returning the
// concrete verification method to enforce.
func (s DesktopAppSpec) VerifyArtifactPlan(rel DesktopArtifactRelease) (VerificationMethod, error) {
	u, err := parseStrictHTTPSURL(rel.URL)
	if err != nil {
		return "", err
	}
	host := strings.ToLower(u.Hostname())
	if !slices.Contains(s.AllowedHTTPSHosts, host) {
		return "", fmt.Errorf("tooladapter: download host %q is not in allowed hosts %q", host, s.AllowedHTTPSHosts)
	}
	if len(s.AllowedURLPrefixes) > 0 && !matchesPinnedPrefix(u, s.AllowedURLPrefixes) {
		return "", fmt.Errorf("tooladapter: download URL %q is outside allowed prefixes", rel.URL)
	}

	if rel.SHA512 != "" {
		if !sha512HexPattern.MatchString(rel.SHA512) {
			return "", errors.New("tooladapter: invalid sha512 digest")
		}
		if len(s.Integrity.StrongHashAlgorithms) > 0 && !slices.Contains(s.Integrity.StrongHashAlgorithms, "sha512") {
			return "", errors.New("tooladapter: sha512 digest is not allowed by integrity policy")
		}
		return VerifySHA512, nil
	}
	if rel.SHA256 != "" {
		if !sha256HexPattern.MatchString(rel.SHA256) {
			return "", errors.New("tooladapter: invalid sha256 digest")
		}
		if len(s.Integrity.StrongHashAlgorithms) > 0 && !slices.Contains(s.Integrity.StrongHashAlgorithms, "sha256") {
			return "", errors.New("tooladapter: sha256 digest is not allowed by integrity policy")
		}
		return VerifySHA256, nil
	}

	if s.SourceType == "apt" && slices.Contains(s.Integrity.StrongHashAlgorithms, "apt-gpg") {
		return VerifyAPTGPG, nil
	}

	if s.Integrity.AllowGCSCRC32CFallback {
		arch := strings.ToLower(strings.TrimSpace(rel.Arch))
		allowedArches := s.Integrity.GCSCRC32CAllowedArches
		if len(allowedArches) == 0 {
			allowedArches = []string{"arm64"}
		}
		if arch == "" || !slices.Contains(allowedArches, arch) {
			return "", fmt.Errorf("tooladapter: GCS crc32c fallback is not permitted for arch %q (allowed: %s)", rel.Arch, strings.Join(allowedArches, ","))
		}
		if host != "storage.googleapis.com" || !matchesPinnedGCSPrefix(u, s.Integrity.GCSCRC32CAllowedPrefixes) {
			return "", fmt.Errorf("tooladapter: GCS crc32c fallback is not permitted for URL %q", rel.URL)
		}
		if rel.GCSCRC32C != "" {
			decoded, err := base64.StdEncoding.DecodeString(rel.GCSCRC32C)
			if err != nil || len(decoded) != 4 {
				return "", errors.New("tooladapter: invalid GCS crc32c digest")
			}
		}
		return VerifyGCSCRC32C, nil
	}

	return "", fmt.Errorf("tooladapter: %s requires a strong hash (%s)", s.AppID, strings.Join(s.Integrity.StrongHashAlgorithms, "/"))
}

func parseStrictHTTPSURL(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n\\\"'") {
		return nil, errors.New("tooladapter: invalid download URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("tooladapter: download URL %q must be strict https", raw)
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, fmt.Errorf("tooladapter: download URL %q must use default HTTPS port", raw)
	}
	// Reject raw path-traversal segments before cleaning so callers cannot sneak
	// out of a pinned prefix via /a/b/../../other.
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		if seg == ".." || strings.Contains(strings.ToLower(seg), "%2e%2e") {
			return nil, fmt.Errorf("tooladapter: download URL %q contains path traversal", raw)
		}
	}
	return u, nil
}

func matchesPinnedPrefix(u *url.URL, prefixes []string) bool {
	cleaned := path.Clean(u.Path)
	host := strings.ToLower(u.Hostname())
	for _, rawPrefix := range prefixes {
		p, err := url.Parse(rawPrefix)
		if err != nil || p.Scheme != "https" || strings.ToLower(p.Hostname()) != host {
			continue
		}
		prefixPath := p.Path
		if !strings.HasSuffix(prefixPath, "/") {
			prefixPath += "/"
		}
		if strings.HasPrefix(u.Path, prefixPath) && strings.HasPrefix(cleaned+"/", prefixPath) {
			return true
		}
	}
	return false
}

func matchesPinnedGCSPrefix(u *url.URL, prefixes []string) bool {
	if strings.ToLower(u.Hostname()) != "storage.googleapis.com" {
		return false
	}
	for _, rawPrefix := range prefixes {
		p, err := url.Parse(rawPrefix)
		if err != nil || p.Scheme != "https" || strings.ToLower(p.Hostname()) != "storage.googleapis.com" {
			continue
		}
		if len(strings.Trim(p.Path, "/")) == 0 {
			continue
		}
		if matchesPinnedPrefix(u, []string{rawPrefix}) {
			return true
		}
	}
	return false
}
