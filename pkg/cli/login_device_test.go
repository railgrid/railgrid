/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cli

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

const pathDeviceVerifyForTest = "/services/authentication/device"

func stubDevicePollWait(t *testing.T) *[]time.Duration {
	t.Helper()
	var mu sync.Mutex
	var waits []time.Duration
	prev := devicePollWait
	devicePollWait = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err()
	}
	t.Cleanup(func() { devicePollWait = prev })
	return &waits
}

func sealTestDeviceResult(encodedKey string, result deviceLoginResult) ([]byte, error) {
	keyBytes, err := base64.RawURLEncoding.DecodeString(encodedKey)
	if err != nil {
		return nil, err
	}
	key, err := ecdh.X25519().NewPublicKey(keyBytes)
	if err != nil {
		return nil, err
	}
	recipient, err := hpke.NewDHKEMPublicKey(key)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return hpke.Seal(recipient, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(deviceLoginHPKEInfo), payload)
}

func testLoginKubeconfig(t *testing.T, clusterURL string) []byte {
	t.Helper()
	kc := clientcmdapi.NewConfig()
	kc.Clusters["ws"] = &clientcmdapi.Cluster{Server: clusterURL}
	kc.AuthInfos["ws"] = &clientcmdapi.AuthInfo{Token: "placeholder"}
	kc.Contexts["ws"] = &clientcmdapi.Context{Cluster: "ws", AuthInfo: "ws"}
	kc.CurrentContext = "ws"
	raw, err := clientcmd.Write(*kc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeDevicePollError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func TestDeviceLoginRetriesSlowDownRateLimitAndTruncatedBody(t *testing.T) {
	s := isolate(t)
	waits := stubDevicePollWait(t)

	result := tenancyv1alpha1.LoginResponse{
		Kubeconfig:   testLoginKubeconfig(t, "https://api.example.com/clusters/home"),
		UserID:       "device-user",
		Email:        "user@example.com",
		IDToken:      "id-token",
		RefreshToken: "refresh-token",
		IssuerURL:    "https://issuer.example.com",
		ClientID:     "railgrid",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}
	deviceCode := oauth2.GenerateVerifier()
	ackNonce := oauth2.GenerateVerifier()
	var polls atomic.Int32
	var acks atomic.Int32
	var ackSawSaved atomic.Bool
	var ciphertext atomic.Pointer[[]byte]

	var server *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+pathDeviceStart, func(w http.ResponseWriter, r *http.Request) {
		sealed, err := sealTestDeviceResult(r.FormValue("recipient_key"), deviceLoginResult{
			LoginResponse: result,
			AckNonce:      ackNonce,
		})
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ciphertext.Store(&sealed)
		_ = json.NewEncoder(w).Encode(oauth2.DeviceAuthResponse{
			DeviceCode:      deviceCode,
			UserCode:        "ABCD-2345",
			VerificationURI: server.URL + pathDeviceVerifyForTest,
			Expiry:          time.Now().Add(time.Minute),
			Interval:        1,
		})
	})
	mux.HandleFunc("POST "+pathDevicePoll, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("device_code") != deviceCode || r.URL.RawQuery != "" {
			t.Error("expected device_code only in POST body")
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		sealed := *ciphertext.Load()
		switch polls.Add(1) {
		case 1:
			writeDevicePollError(w, "authorization_pending")
		case 2:
			writeDevicePollError(w, "slow_down")
		case 3:
			w.Header().Set("Retry-After", "9")
			w.WriteHeader(http.StatusTooManyRequests)
		case 4:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 5:
			// Truncated body triggers unexpected EOF -> retry with backoff.
			w.Header().Set("Content-Length", strconv.Itoa(len(sealed)))
			_, _ = w.Write(sealed[:len(sealed)/2])
		default:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(sealed)
		}
	})
	mux.HandleFunc("POST "+pathDeviceAck, func(w http.ResponseWriter, r *http.Request) {
		saved, err := loadTokens(server.URL)
		_, kcErr := os.Stat(s.Kubeconfig)
		if err == nil && saved.IDToken == result.IDToken && saved.RefreshToken == result.RefreshToken && kcErr == nil {
			ackSawSaved.Store(true)
		}
		acks.Add(1)
		if err := r.ParseForm(); err != nil || r.PostForm.Get("device_code") != deviceCode || r.PostForm.Get("ack_nonce") != ackNonce {
			t.Error("ack must carry device_code and ack_nonce")
		}
		w.WriteHeader(http.StatusNoContent)
	})

	server = httptest.NewTLSServer(mux)
	defer server.Close()

	var out bytes.Buffer
	if err := login(context.Background(), &out, s, loginOptions{server: server.URL, device: true, insecure: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ABCD-2345") || !strings.Contains(out.String(), "Signed in as user@example.com") {
		t.Fatalf("unexpected output: %q", out.String())
	}
	if strings.Contains(out.String(), deviceCode) {
		t.Fatal("device code must not be printed")
	}
	if polls.Load() != 6 || acks.Load() != 1 || !ackSawSaved.Load() {
		t.Fatalf("polls=%d acks=%d ackSawSaved=%v", polls.Load(), acks.Load(), ackSawSaved.Load())
	}
	wantWaits := []time.Duration{
		1 * time.Second,  // initial poll
		1 * time.Second,  // after authorization_pending
		6 * time.Second,  // after slow_down (+5s)
		9 * time.Second,  // after 429 Retry-After: 9
		18 * time.Second, // after 503 (2x)
		30 * time.Second, // after truncated EOF (capped at 30s)
	}
	if !slices.Equal(*waits, wantWaits) {
		t.Fatalf("waits = %v, want %v", *waits, wantWaits)
	}
	user := contexts(t, s).AuthInfos[WorkspaceContext]
	if user.Token != "" || user.Exec == nil || strings.Join(user.Exec.Args, " ") != "get-token --server="+server.URL {
		t.Fatalf("unexpected kubeconfig user: %+v", user)
	}
}

func TestDeviceLoginDoesNotAckAndRestoresTokensWhenKubeconfigWriteFails(t *testing.T) {
	for _, tc := range []struct {
		name        string
		preExisting bool
	}{
		{"removes newly written tokens when no prior session existed", false},
		{"restores prior tokens when a previous session existed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := isolate(t)
			stubDevicePollWait(t)
			// Make kubeconfig path a directory so session.signIn fails after deviceLogin succeeds.
			if err := os.MkdirAll(s.Kubeconfig, 0o700); err != nil {
				t.Fatal(err)
			}

			result := tenancyv1alpha1.LoginResponse{
				Kubeconfig:   testLoginKubeconfig(t, "https://api.example.com/clusters/home"),
				UserID:       "device-user",
				Email:        "user@example.com",
				IDToken:      "new-id-token",
				RefreshToken: "new-refresh-token",
				IssuerURL:    "https://issuer.example.com",
				ClientID:     "railgrid",
				ExpiresAt:    time.Now().Add(time.Hour).Unix(),
			}
			deviceCode := oauth2.GenerateVerifier()
			ackNonce := oauth2.GenerateVerifier()
			var acks atomic.Int32
			var ciphertext atomic.Pointer[[]byte]

			var server *httptest.Server
			mux := http.NewServeMux()
			mux.HandleFunc("POST "+pathDeviceStart, func(w http.ResponseWriter, r *http.Request) {
				sealed, err := sealTestDeviceResult(r.FormValue("recipient_key"), deviceLoginResult{
					LoginResponse: result,
					AckNonce:      ackNonce,
				})
				if err != nil {
					t.Fatal(err)
				}
				ciphertext.Store(&sealed)
				_ = json.NewEncoder(w).Encode(oauth2.DeviceAuthResponse{
					DeviceCode:      deviceCode,
					UserCode:        "ABCD-2345",
					VerificationURI: server.URL + pathDeviceVerifyForTest,
					Expiry:          time.Now().Add(time.Minute),
					Interval:        1,
				})
			})
			mux.HandleFunc("POST "+pathDevicePoll, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(*ciphertext.Load())
			})
			mux.HandleFunc("POST "+pathDeviceAck, func(w http.ResponseWriter, r *http.Request) {
				acks.Add(1)
				w.WriteHeader(http.StatusNoContent)
			})
			server = httptest.NewTLSServer(mux)
			defer server.Close()

			if tc.preExisting {
				if err := saveTokens(server.URL, &tokens{
					IDToken:      "old-id-token",
					RefreshToken: "old-refresh-token",
					ExpiresAt:    time.Now().Add(time.Hour).Unix(),
					IssuerURL:    "https://issuer.example.com",
					ClientID:     "railgrid",
				}); err != nil {
					t.Fatal(err)
				}
			}

			var out bytes.Buffer
			if err := login(context.Background(), &out, s, loginOptions{server: server.URL, device: true, insecure: true}); err == nil {
				t.Fatal("expected error when kubeconfig path is a directory")
			}
			if acks.Load() != 0 {
				t.Fatalf("acks = %d, want 0 when kubeconfig write fails", acks.Load())
			}
			got, err := loadTokens(server.URL)
			if tc.preExisting {
				if err != nil || got.IDToken != "old-id-token" || got.RefreshToken != "old-refresh-token" {
					t.Fatalf("prior tokens not restored: %+v, %v", got, err)
				}
			} else if err != errSignInAgain {
				t.Fatalf("expected new tokens to be removed, got %+v, %v", got, err)
			}
		})
	}
}

func TestDeviceLoginErrorsAndValidation(t *testing.T) {
	t.Run("rejects --device with --token", func(t *testing.T) {
		s := isolate(t)
		var out bytes.Buffer
		err := login(context.Background(), &out, s, loginOptions{server: "https://api.example.com", device: true, token: "t"})
		if err == nil || !strings.Contains(err.Error(), "cannot be used together") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("rejects non-HTTPS server", func(t *testing.T) {
		s := isolate(t)
		var out bytes.Buffer
		err := login(context.Background(), &out, s, loginOptions{server: "http://api.example.com", device: true})
		if err == nil || !strings.Contains(err.Error(), "HTTPS") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("404 reports unsupported server", func(t *testing.T) {
		s := isolate(t)
		server := httptest.NewTLSServer(http.NotFoundHandler())
		defer server.Close()
		var out bytes.Buffer
		err := login(context.Background(), &out, s, loginOptions{server: server.URL, device: true, insecure: true})
		if err == nil || !strings.Contains(err.Error(), "does not support device sign-in") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("rejects cross-origin and control-char display values", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			verificationURI func(serverURL string) string
			userCode        string
		}{
			{
				name:            "cross-origin verification URI",
				verificationURI: func(string) string { return "https://evil.example/services/authentication/device" },
				userCode:        "ABCD-2345",
			},
			{
				name:            "ANSI escape in user code",
				verificationURI: func(u string) string { return u + pathDeviceVerifyForTest },
				userCode:        "ABCD\x1b[31m-2345",
			},
			{
				name:            "newline in verification URI",
				verificationURI: func(u string) string { return u + pathDeviceVerifyForTest + "\nfake" },
				userCode:        "ABCD-2345",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := isolate(t)
				var server *httptest.Server
				server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_ = json.NewEncoder(w).Encode(oauth2.DeviceAuthResponse{
						DeviceCode:      oauth2.GenerateVerifier(),
						UserCode:        tc.userCode,
						VerificationURI: tc.verificationURI(server.URL),
						Expiry:          time.Now().Add(time.Minute),
						Interval:        1,
					})
				}))
				defer server.Close()

				var out bytes.Buffer
				if err := login(context.Background(), &out, s, loginOptions{server: server.URL, device: true, insecure: true}); err == nil {
					t.Fatalf("expected error for %s, output=%q", tc.name, out.String())
				}
				if out.Len() != 0 {
					t.Fatalf("nothing should be printed for invalid response, got %q", out.String())
				}
			})
		}
	})

	t.Run("access_denied, server_error, unknown error, and expired_token", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			pollFunc func(w http.ResponseWriter, recipientKey string)
			wantErr  string
		}{
			{
				name: "access_denied",
				pollFunc: func(w http.ResponseWriter, recipientKey string) {
					sealed, err := sealTestDeviceResult(recipientKey, deviceLoginResult{Error: "access_denied"})
					if err != nil {
						t.Fatal(err)
					}
					w.Header().Set("Content-Type", "application/octet-stream")
					_, _ = w.Write(sealed)
				},
				wantErr: "declined",
			},
			{
				name: "server_error",
				pollFunc: func(w http.ResponseWriter, recipientKey string) {
					sealed, err := sealTestDeviceResult(recipientKey, deviceLoginResult{Error: "server_error"})
					if err != nil {
						t.Fatal(err)
					}
					w.Header().Set("Content-Type", "application/octet-stream")
					_, _ = w.Write(sealed)
				},
				wantErr: "could not complete sign-in",
			},
			{
				name: "unknown error",
				pollFunc: func(w http.ResponseWriter, recipientKey string) {
					sealed, err := sealTestDeviceResult(recipientKey, deviceLoginResult{Error: "unexpected_code"})
					if err != nil {
						t.Fatal(err)
					}
					w.Header().Set("Content-Type", "application/octet-stream")
					_, _ = w.Write(sealed)
				},
				wantErr: "device sign-in failed",
			},
			{
				name: "expired_token",
				pollFunc: func(w http.ResponseWriter, _ string) {
					writeDevicePollError(w, "expired_token")
				},
				wantErr: "expired",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := isolate(t)
				stubDevicePollWait(t)
				var recKey string
				var server *httptest.Server
				mux := http.NewServeMux()
				mux.HandleFunc("POST "+pathDeviceStart, func(w http.ResponseWriter, r *http.Request) {
					recKey = r.FormValue("recipient_key")
					_ = json.NewEncoder(w).Encode(oauth2.DeviceAuthResponse{
						DeviceCode:      oauth2.GenerateVerifier(),
						UserCode:        "ABCD-2345",
						VerificationURI: server.URL + pathDeviceVerifyForTest,
						Expiry:          time.Now().Add(time.Minute),
						Interval:        1,
					})
				})
				mux.HandleFunc("POST "+pathDevicePoll, func(w http.ResponseWriter, r *http.Request) {
					tc.pollFunc(w, recKey)
				})
				server = httptest.NewTLSServer(mux)
				defer server.Close()

				var out bytes.Buffer
				err := login(context.Background(), &out, s, loginOptions{server: server.URL, device: true, insecure: true})
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
			})
		}
	})

	t.Run("large Retry-After is capped at 60s", func(t *testing.T) {
		s := isolate(t)
		waits := stubDevicePollWait(t)
		var polls atomic.Int32
		var server *httptest.Server
		mux := http.NewServeMux()
		mux.HandleFunc("POST "+pathDeviceStart, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(oauth2.DeviceAuthResponse{
				DeviceCode:      oauth2.GenerateVerifier(),
				UserCode:        "ABCD-2345",
				VerificationURI: server.URL + pathDeviceVerifyForTest,
				Expiry:          time.Now().Add(time.Minute),
				Interval:        1,
			})
		})
		mux.HandleFunc("POST "+pathDevicePoll, func(w http.ResponseWriter, r *http.Request) {
			if polls.Add(1) == 1 {
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			writeDevicePollError(w, "expired_token")
		})
		server = httptest.NewTLSServer(mux)
		defer server.Close()

		var out bytes.Buffer
		_ = login(context.Background(), &out, s, loginOptions{server: server.URL, device: true, insecure: true})
		wantWaits := []time.Duration{1 * time.Second, 60 * time.Second}
		if !slices.Equal(*waits, wantWaits) {
			t.Fatalf("waits = %v, want %v", *waits, wantWaits)
		}
	})
}
