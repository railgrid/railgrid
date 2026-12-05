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

package workloadidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Namespace is where the ServiceAccounts live: the one namespace every
	// kcp workspace has. The objects that own them are cluster-scoped.
	Namespace = metav1.NamespaceDefault
	// OwnerLabel marks an object the add-on wrote into a workspace that bound
	// it, with the add-on's name as the value. The export's claim on
	// serviceaccounts selects on it, so the add-on reaches its own
	// ServiceAccounts and no others.
	OwnerLabel = "railgrid.ai/owner"
)

// ErrNotReady is an object whose ServiceAccount the reconciler has not
// created yet, or that is not this object's.
var ErrNotReady = errors.New("the object's workload identity is not ready")

// Owner is an object that has a workload identity. Its status records the
// ServiceAccount; the reconciler writes it, and the users who grant the
// object anything read it there.
type Owner interface {
	client.Object
	// ServiceAccount is the ServiceAccount recorded on the status, empty
	// when there is none yet.
	ServiceAccount() (namespace, name string)
	// SetServiceAccount records it.
	SetServiceAccount(namespace, name string)
}

// uidLength is how many hex characters of the UID's hash a name carries.
const uidLength = 10

// Name is the ServiceAccount of the object named ownerName with uid:
// "<prefix>-<ownerName>-<hash of uid>". The UID is part of it, so an object
// deleted and recreated under the same name never inherits its predecessor's
// bindings. ownerName is shortened if the whole would not be a valid name.
func Name(prefix, ownerName string, uid types.UID) string {
	sum := sha256.Sum256([]byte(uid))
	suffix := hex.EncodeToString(sum[:])[:uidLength]
	room := validation.DNS1123SubdomainMaxLength - len(prefix) - len(suffix) - 2
	if len(ownerName) > room {
		// What is cut off may leave a '-' or '.' at the end, which a name
		// may not have before the next '-'.
		ownerName = strings.TrimRight(ownerName[:room], "-.")
	}
	return prefix + "-" + ownerName + "-" + suffix
}
