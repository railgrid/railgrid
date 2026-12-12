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
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientauthenticationv1 "k8s.io/client-go/pkg/apis/clientauthentication/v1"
)

// newGetTokenCommand is what the kubeconfig of a browser sign-in runs to get
// its token: kubectl, and this command line's own clients, call it for every
// request that needs one. It prints an ExecCredential and nothing else.
func newGetTokenCommand() *cobra.Command {
	var server string
	cmd := &cobra.Command{
		Use:    "get-token",
		Short:  "Print the session's token for kubectl (used by the kubeconfig)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if server == "" {
				return errors.New("--server is required")
			}
			t, err := currentToken(cmd.Context(), server)
			if errors.Is(err, errSignInAgain) {
				return fmt.Errorf("your railgrid session has expired: run 'railgrid login --server %s'", server)
			}
			if err != nil {
				return err
			}
			expires := metav1.NewTime(time.Unix(t.ExpiresAt, 0).Add(-refreshBefore))
			return json.NewEncoder(cmd.OutOrStdout()).Encode(clientauthenticationv1.ExecCredential{
				TypeMeta: metav1.TypeMeta{APIVersion: clientauthenticationv1.SchemeGroupVersion.String(), Kind: "ExecCredential"},
				Status:   &clientauthenticationv1.ExecCredentialStatus{Token: t.IDToken, ExpirationTimestamp: &expires},
			})
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "the console's address the session was signed in at, whose token is wanted")
	return cmd
}
