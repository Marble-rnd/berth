// Package lease builds and manages the objects of a berth lease: the pod and what it needs.
package lease

import (
	"fmt"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/Marble-rnd/berth/internal/config"
)

// Names and labels are shared with the bash client, so both can manage the same leases.
const (
	LabelLease = "berth/lease"
	LabelTier  = "berth/tier"
	LabelImage = "berth/image" // the policy image name; absent when the policy names no images
	LabelOwner = "berth/owner"
	LabelHome  = "berth/home"
	LabelClass = "berth/class"
	AnnoAWS    = "berth/aws-profile"

	PolicyNamespace = "berth-system"
	PolicyName      = "berth-policy"
	DelegationName  = "berth-delegation"
	SecretsName     = "berth-secrets"
	QuotaName       = "berth-limits"
	Container       = "main"

	DefaultWorkDir = "/home/runner/work"
	HostGateway    = "10.0.2.2"
)

var notName = regexp.MustCompile(`[^a-z0-9-]`)

// Who turns a user name into the part of a namespace name: lower case, "_" and "." become "-", anything else is dropped.
func Who(user string) string {
	s := strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(user))
	return notName.ReplaceAllString(s, "")
}

func Namespace(who string) string { return "berth-" + who }

var leaseName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func ValidName(n string) bool { return leaseName.MatchString(n) }

type EnvRef struct{ Name, Secret, Key string }

type Link struct{ Path, Target string }

// Params is everything that decides the shape of one lease.
type Params struct {
	Name, Tier, Who, Namespace, Image string
	ImageName                         string // the policy image name (label berth/image); empty when the policy names none
	Home, Local                       bool
	Limits                            config.Limits
	Region                            string
	EnvRefs                           []EnvRef // variables taken from a Secret in the namespace
	FileEnv                           map[string]string
	Links                             []Link
	HasCreds, HasFiles, HasDelegation bool
	AWSProfile                        string
	WorkSize                          string
	WorkDir                           string // where the ephemeral work volume is mounted; under /home/runner
	HostGateway                       string
	ImagePullSecrets                  []string       // Secrets in the namespace, from the policy
	TunPath                           string         // where on the node the tun device is mounted from; empty is /dev/net/tun
	TierDef                           config.TierDef // the tier's size and placement, from the policy; empty takes the built-in tier of that name
	// OverlayImage, when set, builds the lease the overlay way: the person's own image plus berth's tools added at start (docs/overlay.md).
	// OverlayMode is "volume" (default) or "copy". Sudo is whether this lease asked for sudo (the client has already checked the class allows it).
	OverlayImage, OverlayMode string
	Sudo                      bool
	// ToolboxImage and Tools: the tools this lease mounts from the berth-toolbox image (docs/toolbox.md), sorted. Only with the overlay in volume mode.
	ToolboxImage string
	Tools        []string
	// Shell is the login shell the person chose, by name (bash, zsh, sh); empty is the default (bash when the lease has it, else sh). Overlay only.
	Shell string
	// Claude is the berth/claude annotation value: "full" or "config" (",nopull" appended), empty when the lease was not started with --claude.
	Claude string
}

const initScript = `rm -rf /home/runner/.run; mkdir -p /home/runner/.local/share/docker "$BERTH_WORKDIR"
[ -e /home/runner/.profile ] || cp -a /etc/skel/. /home/runner/
chown 1001:1001 /home/runner /home/runner/.local /home/runner/.local/share /home/runner/.local/share/docker
p=/home/runner; for c in $(echo "${BERTH_WORKDIR#/home/runner/}" | tr / " "); do p=$p/$c; chown 1001:1001 "$p"; done
chown 1001:1001 /home/runner/.[!.]* 2>/dev/null || true
# links to delivered files: drop stale ones made by berth first, then create this lease's; a real file at the path is never replaced
find /home/runner -maxdepth 5 -type l -lname "/run/berth/files/*" -delete 2>/dev/null || true
printf %s "$BERTH_LINKS" | while IFS="|" read -r l t; do [ -n "$l" ] || continue
  p=/home/runner; for c in $(dirname "${l#/home/runner/}" | tr / " "); do [ "$c" = . ] && continue; p=$p/$c; [ -d "$p" ] || { mkdir "$p" && chown 1001:1001 "$p"; }; done
  if [ -e "$l" ] && [ ! -L "$l" ]; then echo "berth: $l exists and is not a link; not replaced"; else ln -sfn "$t" "$l"; fi
done`

const podPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/sdkman/candidates/java/current/bin:/opt/sdkman/candidates/gradle/current/bin:/opt/sdkman/candidates/maven/current/bin"

func q(v string) resource.Quantity { return resource.MustParse(v) }

// resolveTier is the tier's size (the policy's, else the built-in one of that name) and what the lease requests of it: the same as the limit, except
// on a kind cluster, which has no big nodes.
func resolveTier(p Params) (tier config.TierDef, reqCPU, reqMem string, err error) {
	tier = p.TierDef
	if tier.CPU == "" || tier.Memory == "" {
		b, ok := config.BuiltinTiers[p.Tier]
		if !ok {
			return tier, "", "", fmt.Errorf("unknown tier %q", p.Tier)
		}
		if tier.CPU == "" {
			tier.CPU = b.CPU
		}
		if tier.Memory == "" {
			tier.Memory = b.Memory
		}
	}
	reqCPU, reqMem = string(tier.CPU), string(tier.Memory)
	if p.Local {
		reqCPU, reqMem = "100m", "256Mi"
	}
	return tier, reqCPU, reqMem, nil
}

// leaseEnv is what a lease gets whatever its shape: the AWS region, variables taken from Secrets, and variables that point at delivered files.
func leaseEnv(p Params) []corev1.EnvVar {
	var env []corev1.EnvVar
	if p.Region != "" {
		env = append(env, corev1.EnvVar{Name: "AWS_DEFAULT_REGION", Value: p.Region}, corev1.EnvVar{Name: "AWS_REGION", Value: p.Region})
	}
	for _, r := range p.EnvRefs {
		env = append(env, corev1.EnvVar{Name: r.Name, ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: r.Secret}, Key: r.Key}}})
	}
	for name, file := range p.FileEnv {
		env = append(env, corev1.EnvVar{Name: name, Value: "/run/berth/files/" + file})
	}
	return env
}

// leaseSecretVolumes are the delivered credentials, files and the delegation config, with where each is mounted.
func leaseSecretVolumes(p Params) (volumes []corev1.Volume, mounts []corev1.VolumeMount) {
	if p.HasCreds {
		volumes = append(volumes, corev1.Volume{Name: "creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "creds-" + p.Name, DefaultMode: ptr.To(int32(0o440))}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "creds", MountPath: "/run/berth/creds", ReadOnly: true})
	}
	if p.HasFiles {
		volumes = append(volumes, corev1.Volume{Name: "files", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "files-" + p.Name, DefaultMode: ptr.To(int32(0o440))}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "files", MountPath: "/run/berth/files", ReadOnly: true})
	}
	if p.HasDelegation {
		volumes = append(volumes, corev1.Volume{Name: "delegation", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: DelegationName}, Optional: ptr.To(true)}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "delegation", MountPath: "/run/berth/config", ReadOnly: true})
	}
	return volumes, mounts
}

func (p Params) Labels() map[string]string {
	l := map[string]string{LabelLease: p.Name, LabelTier: p.Tier, LabelOwner: p.Who, LabelHome: fmt.Sprint(p.Home)}
	if p.ImageName != "" {
		l[LabelImage] = p.ImageName
	}
	return l
}

// BuildPod is the lease pod. It is not privileged: Docker runs rootless in a user namespace.
func BuildPod(p Params) (*corev1.Pod, error) {
	if p.OverlayImage != "" {
		return buildOverlayPod(p)
	}
	tier, reqCPU, reqMem, err := resolveTier(p)
	if err != nil {
		return nil, err
	}
	work := p.WorkSize
	if work == "" {
		work = "50Gi"
	}
	gw := p.HostGateway
	if gw == "" {
		gw = HostGateway
	}
	_ = gw // used by DockerConfigMap, kept here so callers pass one set of parameters

	workDir := p.WorkDir
	if workDir == "" {
		workDir = DefaultWorkDir
	}
	if !strings.HasPrefix(workDir, "/home/runner/") {
		return nil, fmt.Errorf("the work directory %q must be under /home/runner", workDir)
	}
	var links strings.Builder
	for _, l := range p.Links {
		fmt.Fprintf(&links, "%s|%s\n", l.Path, l.Target)
	}

	env := []corev1.EnvVar{
		{Name: "PATH", Value: podPath},
		{Name: "USER", Value: "runner"}, // kubectl exec sets none; scripts build tags like dev-$USER
		{Name: "LOGNAME", Value: "runner"},
		{Name: "COREPACK_ENABLE_DOWNLOAD_PROMPT", Value: "0"},
		{Name: "COREPACK_ENABLE_AUTO_PIN", Value: "0"},
		{Name: "XDG_RUNTIME_DIR", Value: "/tmp/xdg"}, // runtime state must never live in a persistent home
		{Name: "DOCKER_HOST", Value: "unix:///tmp/xdg/docker.sock"},
		{Name: "DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK", Value: "false"}, // lets containers reach host.docker.internal
		{Name: "BERTH_GRACE", Value: fmt.Sprint(p.Limits.Grace)},
		{Name: "BERTH_IDLE", Value: fmt.Sprint(p.Limits.Idle)},
		{Name: "BERTH_TTL", Value: fmt.Sprint(p.Limits.TTL)},
	}
	if p.Region != "" {
		env = append(env, corev1.EnvVar{Name: "AWS_DEFAULT_REGION", Value: p.Region}, corev1.EnvVar{Name: "AWS_REGION", Value: p.Region})
	}
	for _, r := range p.EnvRefs {
		env = append(env, corev1.EnvVar{Name: r.Name, ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: r.Secret}, Key: r.Key}}})
	}
	for name, file := range p.FileEnv {
		env = append(env, corev1.EnvVar{Name: name, Value: "/run/berth/files/" + file})
	}

	homeVol := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
	if p.Home {
		homeVol = corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "home"}}
	}
	workSize := q(work)
	genSize := q("16Mi")
	volumes := []corev1.Volume{
		{Name: "home", VolumeSource: homeVol},
		{Name: "docker-data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "work", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &workSize}}},
		{Name: "gen", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &genSize}}},
		{Name: "tun", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: tunHostPath(p.TunPath), Type: ptr.To(corev1.HostPathCharDev)}}},
		{Name: "docker-config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "docker-" + p.Name}, DefaultMode: ptr.To(int32(0o444))}}},
	}
	mounts := []corev1.VolumeMount{
		{Name: "home", MountPath: "/home/runner"},
		{Name: "docker-data", MountPath: "/home/runner/.local/share/docker"},
		{Name: "work", MountPath: workDir},
		{Name: "gen", MountPath: "/run/berth/gen"},
		{Name: "docker-config", MountPath: "/etc/docker/daemon.json", SubPath: "daemon.json", ReadOnly: true},
		{Name: "tun", MountPath: "/dev/net/tun"},
	}
	if p.HasCreds {
		volumes = append(volumes, corev1.Volume{Name: "creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "creds-" + p.Name, DefaultMode: ptr.To(int32(0o440))}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "creds", MountPath: "/run/berth/creds", ReadOnly: true})
	}
	if p.HasFiles {
		volumes = append(volumes, corev1.Volume{Name: "files", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "files-" + p.Name, DefaultMode: ptr.To(int32(0o440))}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "files", MountPath: "/run/berth/files", ReadOnly: true})
	}
	if p.HasDelegation {
		volumes = append(volumes, corev1.Volume{Name: "delegation", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: DelegationName}, Optional: ptr.To(true)}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "delegation", MountPath: "/run/berth/config", ReadOnly: true})
	}

	annotations := map[string]string{AnnoAWS: p.AWSProfile}
	if p.Claude != "" {
		annotations[AnnoClaude] = p.Claude
	}
	initMounts := []corev1.VolumeMount{mounts[0], mounts[1], mounts[2]}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: p.Namespace, Labels: p.Labels(), Annotations: annotations},
		Spec: corev1.PodSpec{
			ActiveDeadlineSeconds:         ptr.To(int64(p.Limits.TTL + 60)), // enforced by Kubernetes itself, even if berth-init is bypassed
			HostUsers:                     ptr.To(false),
			ImagePullSecrets:              pullRefs(p.ImagePullSecrets),
			NodeSelector:                  tier.NodeSelector,
			Tolerations:                   tolerations(tier.Tolerations),
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: ptr.To(int64(5)),
			SecurityContext: &corev1.PodSecurityContext{
				FSGroup: ptr.To(int64(1001)), FSGroupChangePolicy: ptr.To(corev1.FSGroupChangeOnRootMismatch),
			},
			InitContainers: []corev1.Container{{
				Name: "init-home", Image: p.Image, ImagePullPolicy: corev1.PullIfNotPresent,
				Command:         []string{"sh", "-ec", initScript},
				Env:             []corev1.EnvVar{{Name: "BERTH_LINKS", Value: links.String()}, {Name: "BERTH_WORKDIR", Value: workDir}},
				SecurityContext: &corev1.SecurityContext{RunAsUser: ptr.To(int64(0))},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: q("10m"), corev1.ResourceMemory: q("16Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: q("200m"), corev1.ResourceMemory: q("128Mi")},
				},
				VolumeMounts: initMounts,
			}},
			Containers: []corev1.Container{{
				Name: Container, Image: p.Image, ImagePullPolicy: corev1.PullIfNotPresent,
				Command: []string{"/opt/berth/berth-init"},
				Env:     env,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: q(reqCPU), corev1.ResourceMemory: q(reqMem)},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: q(string(tier.CPU)), corev1.ResourceMemory: q(string(tier.Memory))},
				},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptr.To(true), // newuidmap and newgidmap carry file capabilities
					ProcMount:                ptr.To(corev1.UnmaskedProcMount),
					SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
					AppArmorProfile:          &corev1.AppArmorProfile{Type: corev1.AppArmorProfileTypeUnconfined},
				},
				VolumeMounts: mounts,
			}},
			Volumes: volumes,
		},
	}
	return pod, nil
}

// DockerConfigMap is the lease's Docker daemon configuration, mounted over /etc/docker/daemon.json. host-gateway-ip lets containers reach
// services published by other containers (and anything on the lease's localhost) at host.docker.internal.
func DockerConfigMap(p Params) *corev1.ConfigMap {
	gw := p.HostGateway
	if gw == "" {
		gw = HostGateway
	}
	daemon := fmt.Sprintf(`{"storage-driver":"overlay2","default-runtime":"crun","runtimes":{"crun":{"path":"/usr/local/bin/crun"}},"host-gateway-ip":%q}`, gw)
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "docker-" + p.Name, Namespace: p.Namespace},
		Data:       map[string]string{"daemon.json": daemon},
	}
}

func BuildQuota(ns string, v config.QuotaValues) *corev1.ResourceQuota {
	return &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: QuotaName, Namespace: ns},
		Spec: corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{
			corev1.ResourcePods: q(v.Pods), corev1.ResourceLimitsCPU: q(v.CPU), corev1.ResourceLimitsMemory: q(v.Memory), corev1.ResourceRequestsStorage: q(v.Storage),
		}},
	}
}

func BuildPVC(ns, size, storageClass, access string) *corev1.PersistentVolumeClaim {
	if size == "" {
		size = "20Gi"
	}
	if access == "" {
		access = "ReadWriteOnce"
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "home", Namespace: ns},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.PersistentVolumeAccessMode(access)},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: q(size)}},
		},
	}
	if storageClass != "" {
		pvc.Spec.StorageClassName = &storageClass
	}
	return pvc
}

func pullRefs(names []string) []corev1.LocalObjectReference {
	var refs []corev1.LocalObjectReference
	for _, n := range names {
		refs = append(refs, corev1.LocalObjectReference{Name: n})
	}
	return refs
}

func tunHostPath(p string) string {
	if p == "" {
		return config.DefaultTunPath
	}
	return p
}

// tolerations turns the tier's tolerations into the pod's. An operator left out is Equal, as Kubernetes defaults it, so what admission compares is
// what the client wrote.
func tolerations(in []config.Toleration) []corev1.Toleration {
	var out []corev1.Toleration
	for _, t := range in {
		op := corev1.TolerationOpEqual
		if t.Operator == "Exists" {
			op = corev1.TolerationOpExists
		}
		out = append(out, corev1.Toleration{Key: t.Key, Operator: op, Value: t.Value, Effect: corev1.TaintEffect(t.Effect)})
	}
	return out
}
