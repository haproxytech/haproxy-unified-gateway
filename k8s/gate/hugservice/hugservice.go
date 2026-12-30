// Copyright 2025 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package hugservice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// reservedPortNames lists service port names that are not managed by
// VirtualListeners and must be preserved as-is when reconciling.
var reservedPortNames = map[string]bool{
	"stat":    true,
	"metrics": true,
}

// ServiceReconciler reconciles the HUG Kubernetes Service ports against the
// active set of VirtualListeners.
type ServiceReconciler struct {
	client client.Client
	logger *slog.Logger
	// lastLogged remembers the last error class logged per failure source so a
	// retrying reconcile logs a repeated error at Debug instead of Error.
	lastLogged map[string]string
	labelKey   string
	labelVal   string
	logMu      sync.Mutex
}

// New creates a ServiceReconciler. The provided logger is wrapped with the
// "hugservice" category so its output can be filtered independently.
func New(k8sClient client.Client, labelKey, labelVal string, logger *slog.Logger) *ServiceReconciler {
	return &ServiceReconciler{
		client:   k8sClient,
		labelKey: labelKey,
		labelVal: labelVal,
		logger:   logger.With(logging.LogAttrCategory(logging.LogCategoryHugService)),
	}
}

// errorSignature identifies a failure class for log deduplication: the
// Kubernetes StatusReason when the error is an API error, otherwise its text.
func errorSignature(err error) string {
	if reason := apierrors.ReasonForError(err); reason != "" && string(reason) != "Unknown" {
		return string(reason)
	}
	var sig strings.Builder
	for e := err; e != nil; e = errors.Unwrap(e) {
		fmt.Fprintf(&sig, "%T|", e)
	}
	return sig.String()
}

// logFailure logs a failure at Error level once per failure class per source
// and at Debug while that class repeats across retries. A success or no-op
// clears the source, so a later failure logs at Error again.
func (r *ServiceReconciler) logFailure(ctx context.Context, source, msg string, err error, attrs ...slog.Attr) {
	signature := errorSignature(err)
	r.logMu.Lock()
	if r.lastLogged == nil {
		r.lastLogged = make(map[string]string)
	}
	repeated := r.lastLogged[source] == signature
	r.lastLogged[source] = signature
	r.logMu.Unlock()
	level := slog.LevelError
	if repeated {
		level = slog.LevelDebug
	}
	attrs = append(attrs, logging.LogAttrError(err))
	r.logger.LogAttrs(ctx, level, msg, attrs...)
}

func (r *ServiceReconciler) clearFailure(source string) {
	r.logMu.Lock()
	delete(r.lastLogged, source)
	r.logMu.Unlock()
}

func (r *ServiceReconciler) pruneLoggedServices(services []corev1.Service) {
	current := make(map[string]struct{}, len(services))
	for _, svc := range services {
		current["patch:"+svc.Namespace+"/"+svc.Name] = struct{}{}
	}
	r.logMu.Lock()
	for source := range r.lastLogged {
		if !strings.HasPrefix(source, "patch:") {
			continue
		}
		if _, ok := current[source]; !ok {
			delete(r.lastLogged, source)
		}
	}
	r.logMu.Unlock()
}

// desiredListenerPort pairs a VirtualListener's identity with the ServicePort
// its port needs.
type desiredListenerPort struct {
	virtualListenerName tree.VirtualListenerName
	servicePort         corev1.ServicePort
}

// ReconcilePorts finds all Services labelled with the HUG label and reconciles
// their ports so that:
//   - Reserved ports (stat, metrics) are left untouched.
//   - All other ports are replaced by the current set of VirtualListener ports.
//
// It returns the VirtualListeners whose ports are not backed by every matching
// Service, retryNeeded when a retryable Service reconcile failure occurred
// (including one that leaves no VirtualListener port missing, e.g. removing a
// stale port failed; a list failure only retries when there are desired
// listeners), and verified when at least one Service was listed and
// reconciled. A failed patch leaves the ports it had to add unpublished, while
// ports already present on the Service stay published; a non-permanent list
// failure marks every desired VirtualListener unconfirmed and a permanent one
// marks it a permanent failure. Callers use the publication to avoid reporting
// a listener Programmed while its Service port is missing, and retryNeeded to
// retry the Service patch without changing listener conditions. An empty map
// with verified false means the label key is empty (reconciliation disabled),
// no Service matches the label, or a list failure occurred with no desired
// listeners.
func (r *ServiceReconciler) ReconcilePorts(ctx context.Context, virtualListeners map[string]*tree.VirtualListener) (publication tree.UnpublishedPorts, retryNeeded, verified bool) {
	if r.labelKey == "" {
		r.logger.LogAttrs(ctx, slog.LevelDebug, "HUG service label key is empty, skipping port reconciliation")
		return nil, false, false
	}
	desiredVLPorts := r.buildVirtualListenerServicePorts(virtualListeners)
	svcList := &corev1.ServiceList{}
	if err := r.client.List(ctx, svcList, client.MatchingLabels{
		r.labelKey: r.labelVal,
	}); err != nil {
		r.logFailure(ctx, "list", "Failed to list HUG services for port reconciliation", err)
		permanent := isPermanentPortError(err)
		listErr := fmt.Errorf("could not list HUG services: %w", err)
		return unpublishedPortsForError(desiredVLPorts, listErr, permanent), len(desiredVLPorts) > 0 && !permanent, false
	}
	r.clearFailure("list")
	r.pruneLoggedServices(svcList.Items)
	if len(svcList.Items) == 0 {
		return nil, false, false
	}

	for i := range svcList.Items {
		missing, serviceRetry := r.reconcileServicePorts(ctx, &svcList.Items[i], desiredVLPorts)
		if serviceRetry && len(missing) == 0 {
			retryNeeded = true
		}
		for name, failure := range missing {
			if publication == nil {
				publication = make(tree.UnpublishedPorts)
			}
			if existing, recorded := publication[name]; recorded {
				publication[name] = existing.Merge(failure)
				continue
			}
			publication[name] = failure
		}
	}
	if publication.RequiresRetry() {
		retryNeeded = true
	}
	return publication, retryNeeded, true
}

// isPermanentPortError reports whether retrying a Service API call cannot
// resolve the error. Authorization failures stay retryable: tokens rotate and
// RBAC bindings can be repaired without another watched event.
func isPermanentPortError(err error) bool {
	return apierrors.IsInvalid(err) || apierrors.IsBadRequest(err)
}

// unpublishedPortsForError marks every desired VirtualListener as unpublished
// with err, for failures that leave the Service ports unknown (listing the
// Services). A non-permanent failure is unconfirmed (may still be published); a
// permanent one is a permanent failure.
func unpublishedPortsForError(desiredVLPorts []desiredListenerPort, err error, permanent bool) tree.UnpublishedPorts {
	if len(desiredVLPorts) == 0 {
		return nil
	}
	kind := tree.UnpublishedUnconfirmed
	if permanent {
		kind = tree.UnpublishedPermanentFailure
	}
	publication := make(tree.UnpublishedPorts, len(desiredVLPorts))
	for _, desired := range desiredVLPorts {
		publication[desired.virtualListenerName] = tree.NewUnpublishedPort(desired.servicePort.Port, err, kind)
	}
	return publication
}

// buildVirtualListenerServicePorts converts the active VirtualListeners into
// ServicePort entries. Port names are derived from the VirtualListener name with
// underscores replaced by hyphens to satisfy the DNS-label requirement. A
// VirtualListener without a name is skipped: its identity could not match a
// listener's VirtualListenerName.
func (r *ServiceReconciler) buildVirtualListenerServicePorts(virtualListeners map[string]*tree.VirtualListener) []desiredListenerPort {
	ports := make([]desiredListenerPort, 0, len(virtualListeners))
	seenNames := make(map[string]tree.VirtualListenerName, len(virtualListeners))
	for _, vl := range virtualListeners {
		if vl.Name == "" {
			continue
		}
		portNum := int32(vl.Port)
		name := strings.ReplaceAll(vl.Name, "_", "-")
		if previous, duplicate := seenNames[name]; duplicate {
			r.logger.LogAttrs(context.Background(), slog.LevelWarn,
				"Two VirtualListeners map to the same Service port name; keeping the first",
				slog.String("servicePortName", name),
				slog.String("kept", string(previous)),
				slog.String("skipped", string(vl.Name)),
			)
			continue
		}
		seenNames[name] = tree.VirtualListenerName(vl.Name)
		ports = append(ports, desiredListenerPort{
			virtualListenerName: tree.VirtualListenerName(vl.Name),
			servicePort: corev1.ServicePort{
				Name:       name,
				Protocol:   corev1.ProtocolTCP,
				Port:       portNum,
				TargetPort: intstr.FromInt32(portNum),
			},
		})
	}
	return ports
}

func servicePortsOf(desiredVLPorts []desiredListenerPort) []corev1.ServicePort {
	ports := make([]corev1.ServicePort, len(desiredVLPorts))
	for i, desired := range desiredVLPorts {
		ports[i] = desired.servicePort
	}
	return ports
}

// reconcileServicePorts patches a single Service's port list if it differs from
// the desired state (reserved ports + VirtualListener ports). It returns the
// VirtualListeners whose ports remain off the Service after the attempt, and
// whether the caller must retry the patch (even when no listener port is
// missing).
func (r *ServiceReconciler) reconcileServicePorts(ctx context.Context, svc *corev1.Service, desiredVLPorts []desiredListenerPort) (map[tree.VirtualListenerName]tree.UnpublishedPort, bool) {
	existingPorts := svc.Spec.Ports
	desiredServicePorts := servicePortsOf(desiredVLPorts)
	desiredPorts := buildDesiredPorts(existingPorts, desiredServicePorts)
	source := "patch:" + svc.Namespace + "/" + svc.Name

	// A desired VirtualListener port dropped by buildDesiredPorts collides
	// with a reserved Service port number. Patching cannot publish it while
	// that reserved port holds the number, so it is a permanent failure.
	dropped := missingVirtualListenerPorts(desiredPorts, desiredVLPorts,
		errors.New("port number is reserved by another Service port"), true)

	if portsEqual(existingPorts, desiredPorts) {
		r.clearFailure(source)
		return dropped, false
	}

	patch := client.MergeFrom(svc.DeepCopy())
	svc.Spec.Ports = desiredPorts
	if err := r.client.Patch(ctx, svc, patch); err != nil {
		r.logFailure(ctx, source, "Failed to patch HUG service ports", err,
			slog.String("service", svc.Namespace+"/"+svc.Name))
		permanent := isPermanentPortError(err)
		patchErr := fmt.Errorf("patching Service %s/%s: %w", svc.Namespace, svc.Name, err)
		missing := missingVirtualListenerPorts(existingPorts, desiredVLPorts, patchErr, permanent)
		for name, port := range dropped {
			if existing, ok := missing[name]; ok {
				missing[name] = existing.Merge(port)
				continue
			}
			if missing == nil {
				missing = make(map[tree.VirtualListenerName]tree.UnpublishedPort)
			}
			missing[name] = port
		}
		return missing, !permanent
	}
	r.clearFailure(source)
	r.logDroppedPorts(ctx, svc, desiredPorts, desiredServicePorts)
	r.logger.LogAttrs(
		ctx, slog.LevelInfo,
		"Reconciled HUG service ports",
		slog.String("service", svc.Namespace+"/"+svc.Name),
		slog.Int("ports", len(desiredPorts)),
	)
	return dropped, false
}

// missingVirtualListenerPorts returns the VirtualListeners whose desired port
// the existing Service ports do not already carry, all tagged with err.
func missingVirtualListenerPorts(existingPorts []corev1.ServicePort, desiredVLPorts []desiredListenerPort, err error, permanent bool) map[tree.VirtualListenerName]tree.UnpublishedPort {
	var missing map[tree.VirtualListenerName]tree.UnpublishedPort
	kind := tree.UnpublishedConfirmedMissing
	if permanent {
		kind = tree.UnpublishedPermanentFailure
	}
	for _, desired := range desiredVLPorts {
		if servicePortMatches(existingPorts, desired.servicePort) {
			continue
		}
		if missing == nil {
			missing = make(map[tree.VirtualListenerName]tree.UnpublishedPort)
		}
		missing[desired.virtualListenerName] = tree.NewUnpublishedPort(desired.servicePort.Port, err, kind)
	}
	return missing
}

// servicePortMatches reports whether a Service port exposes the desired
// listener reachability: same protocol, port, and target port. The ServicePort
// name is cosmetic for reachability and is deliberately ignored, so an
// already-working port under another name is not reported unpublished when a
// rename patch fails.
func servicePortMatches(ports []corev1.ServicePort, desired corev1.ServicePort) bool {
	for _, p := range ports {
		if p.Protocol == desired.Protocol && p.Port == desired.Port && p.TargetPort == desired.TargetPort {
			return true
		}
	}
	return false
}

// logDroppedPorts warns about ports present on the Service that won't survive
// reconcile. Helps users trace user-supplied nodePort/port values (e.g. from
// Helm chart service.http/https) that disappear because no Gateway listener
// uses that port number.
//
// It also reports the requested VirtualListener ports that buildDesiredPorts
// refused to merge: they are absent from the Service for a reason (their number
// is reserved), and nothing else would tell the operator why.
func (r *ServiceReconciler) logDroppedPorts(ctx context.Context, svc *corev1.Service, desired, desiredVLPorts []corev1.ServicePort) {
	keep := make(map[string]bool, len(desired))
	reservedPortNumbers := make(map[int32]bool, len(desired))
	for _, p := range desired {
		keep[p.Name] = true
		if reservedPortNames[p.Name] {
			reservedPortNumbers[p.Port] = true
		}
	}
	for _, p := range svc.Spec.Ports {
		if keep[p.Name] {
			continue
		}
		r.logger.LogAttrs(
			ctx, slog.LevelWarn,
			"Dropping Service port not backed by any Gateway listener",
			slog.String("service", svc.Namespace+"/"+svc.Name),
			slog.String("name", p.Name),
			slog.Int("port", int(p.Port)),
			slog.Int("nodePort", int(p.NodePort)),
		)
	}
	for _, p := range desiredVLPorts {
		if !reservedPortNumbers[p.Port] {
			continue
		}
		r.logger.LogAttrs(
			ctx, slog.LevelWarn,
			"Refusing to publish a Service port on a reserved port number",
			slog.String("service", svc.Namespace+"/"+svc.Name),
			slog.String("name", p.Name),
			slog.Int("port", int(p.Port)),
		)
	}
}

// buildDesiredPorts merges the current Service ports with the desired set of
// VirtualListener-derived ports (keeps reserved ports as-is, append the
// VL ports, carrying over the NodePort assigned on the existing Service
// whenever the port number matches - to keep it stable).
//
// A VirtualListener port that carries a reserved number is dropped: the port
// list would hold that number twice, the apiserver rejects the whole patch, and
// every other listener would stop being published with it. The listener itself
// is already refused by the reserved-port check of the tree, so nothing is lost
// here -- this only keeps one bad port from taking the rest of the list down.
func buildDesiredPorts(existing, desiredVLPorts []corev1.ServicePort) []corev1.ServicePort {
	existingNodePortByPort := make(map[int32]int32, len(existing))
	var reservedPorts []corev1.ServicePort
	reservedPortNumbers := make(map[int32]bool, len(reservedPortNames))
	for _, p := range existing {
		if p.NodePort != 0 {
			existingNodePortByPort[p.Port] = p.NodePort
		}
		if reservedPortNames[p.Name] {
			reservedPorts = append(reservedPorts, p)
			reservedPortNumbers[p.Port] = true
		}
	}

	merged := make([]corev1.ServicePort, 0, len(reservedPorts)+len(desiredVLPorts))
	merged = append(merged, reservedPorts...)
	for _, dp := range desiredVLPorts {
		if reservedPortNumbers[dp.Port] {
			continue
		}
		if dp.NodePort == 0 {
			if np, ok := existingNodePortByPort[dp.Port]; ok {
				dp.NodePort = np
			}
		}
		merged = append(merged, dp)
	}
	return merged
}

// portsEqual returns true if both slices describe the same set of ports
// (matched by name, port, and targetPort, order-independent).
// NodePort is intentionally excluded from the comparison: it is assigned by
// Kubernetes (or the user, via NodePort-typed Services) and carried over by
// buildDesiredPorts, so a reconcile that only differs by NodePort should not
// trigger a patch.
func portsEqual(a, b []corev1.ServicePort) bool {
	if len(a) != len(b) {
		return false
	}
	type portKey struct {
		targetport intstr.IntOrString
		name       string
		port       int32
	}
	aMap := make(map[portKey]bool, len(a))
	for _, p := range a {
		aMap[portKey{name: p.Name, port: p.Port, targetport: p.TargetPort}] = true
	}
	for _, p := range b {
		if !aMap[portKey{name: p.Name, port: p.Port, targetport: p.TargetPort}] {
			return false
		}
	}
	return true
}
