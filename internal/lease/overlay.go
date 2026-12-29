package lease

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/Marble-rnd/berth/internal/config"
)

// The overlay pod (docs/overlay.md): the person's own image, with berth's tools added at start by two init containers. The names, commands and paths
// below are the contract with the chart's admission policy, which allows exactly these and nothing else; change them in both places.
const (
	InitOverlay = "berth-overlay" // runs in the berth-tools image: lays the bundle down, gives file capabilities
	InitPrepare = "berth-prepare" // runs in the person's image, as root: the user, the home and work directories, links to delivered files

	AnnoSudo  = "berth/sudo"  // "true" when the lease asked for sudo; admission checks the class allows it
	AnnoShell = "berth/shell" // the login shell the person chose, by name (bash, zsh or sh); berth-prepare writes it into the lease user's passwd entry
	AnnoTools = "berth/tools" // the lease's tools, sorted and comma-separated; admission checks it names exactly the tools mounted, and the class may have them

	// Each tool is mounted from the toolbox image volume's tools/NAME at ToolsRoot/NAME. The path is part of the tool: its programs find their libraries
	// through an interpreter path baked in at build time (toolbox/scripts/bundle.sh). ToolsRoot sits beside /opt/berth, not under it: /opt/berth is a
	// read-only mount, and a mount point cannot be made inside one.
	ToolsRoot    = "/opt/berth-tools"
	ToolboxVol   = "toolbox"
	toolboxInDir = "tools" // the directory of the image that holds one directory per tool

	overlayBusybox = "/opt/berth/libexec/busybox"
	OverlayInit    = "/opt/berth/libexec/berth-init" // the main container's start script (run by the bundled busybox)

	// ProfileSnippet is the file that keeps berth's tools on PATH in login shells (the image's /etc/profile resets PATH). berth-prepare writes it into
	// the etc-overlay volume; the main container mounts it read-only. Admission allows exactly this mount and nothing else under /etc/profile.d.
	ProfileSnippet = "/etc/profile.d/zz-berth.sh"
)

// OverlayCommands are the commands the client sets, which admission compares against.
var (
	OverlayInitCommand    = []string{"/bundle/libexec/busybox", "sh", "/bundle/libexec/berth-overlay"}
	OverlayPrepareCommand = []string{overlayBusybox, "sh", "/opt/berth/libexec/berth-prepare"}
	OverlayMainCommand    = []string{overlayBusybox, "sh", OverlayInit}
)

func overlayRO(mode string) string {
	if mode == config.OverlayCopy {
		return "/opt/berth"
	}
	return "/opt/berth-ro/bundle"
}

func buildOverlayPod(p Params) (*corev1.Pod, error) {
	tier, reqCPU, reqMem, err := resolveTier(p)
	if err != nil {
		return nil, err
	}
	mode := p.OverlayMode
	if mode == "" {
		mode = config.OverlayVolume
	}
	if mode != config.OverlayVolume && mode != config.OverlayCopy {
		return nil, fmt.Errorf("overlay mode %q must be volume or copy", mode)
	}
	work := p.WorkSize
	if work == "" {
		work = "50Gi"
	}
	workDir := p.WorkDir
	if workDir == "" {
		workDir = DefaultWorkDir
	}
	if !strings.HasPrefix(workDir, "/home/runner/") {
		return nil, fmt.Errorf("the work directory %q must be under /home/runner", workDir)
	}
	gw := p.HostGateway
	if gw == "" {
		gw = HostGateway
	}
	var links strings.Builder
	for _, l := range p.Links {
		fmt.Fprintf(&links, "%s|%s\n", l.Path, l.Target)
	}
	sudo := "0"
	if p.Sudo {
		sudo = "1"
	}

	// The image's own PATH is kept (berth-session builds a person's PATH from it); berth-init and berth-session export the rest of what Docker needs.
	env := []corev1.EnvVar{
		{Name: "HOME", Value: "/home/runner"},
		{Name: "USER", Value: "runner"}, // kubectl exec sets none; scripts build tags like dev-$USER
		{Name: "LOGNAME", Value: "runner"},
		{Name: "COREPACK_ENABLE_DOWNLOAD_PROMPT", Value: "0"},
		{Name: "COREPACK_ENABLE_AUTO_PIN", Value: "0"},
		{Name: "XDG_RUNTIME_DIR", Value: "/tmp/xdg"}, // runtime state must never live in a persistent home
		{Name: "DOCKER_HOST", Value: "unix:///tmp/xdg/docker.sock"},
		{Name: "DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK", Value: "false"}, // lets containers reach host.docker.internal
		{Name: "AWS_CONFIG_FILE", Value: "/run/berth/gen/aws-config"},                // written by berth-init from the delivered credentials (the older image baked these in)
		{Name: "KUBECONFIG", Value: "/run/berth/gen/kube-config"},
		{Name: "BERTH_RO", Value: overlayRO(mode)},
		{Name: "BERTH_HOST_GATEWAY", Value: gw}, // berth-init puts it into the daemon's host-gateway-ip
		{Name: "BERTH_GRACE", Value: fmt.Sprint(p.Limits.Grace)},
		{Name: "BERTH_IDLE", Value: fmt.Sprint(p.Limits.Idle)},
		{Name: "BERTH_TTL", Value: fmt.Sprint(p.Limits.TTL)},
	}
	env = append(env, leaseEnv(p)...)

	homeVol := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
	if p.Home {
		homeVol = corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "home"}}
	}
	workSize, genSize := q(work), q("16Mi")
	volumes := []corev1.Volume{
		{Name: "berth", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "etc-overlay", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "home", VolumeSource: homeVol},
		{Name: "docker-data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "work", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &workSize}}},
		{Name: "gen", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &genSize}}},
		{Name: "tun", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: tunHostPath(p.TunPath), Type: ptr.To(corev1.HostPathCharDev)}}},
	}
	mounts := []corev1.VolumeMount{
		{Name: "berth", MountPath: "/opt/berth", ReadOnly: true},
		{Name: "home", MountPath: "/home/runner"},
		{Name: "docker-data", MountPath: "/home/runner/.local/share/docker"},
		{Name: "work", MountPath: workDir},
		{Name: "gen", MountPath: "/run/berth/gen"},
		{Name: "tun", MountPath: "/dev/net/tun"},
		{Name: "etc-overlay", MountPath: "/etc/passwd", SubPath: "passwd"},
		{Name: "etc-overlay", MountPath: "/etc/group", SubPath: "group"},
		{Name: "etc-overlay", MountPath: "/etc/subuid", SubPath: "subuid"},
		{Name: "etc-overlay", MountPath: "/etc/subgid", SubPath: "subgid"},
		// a login shell resets PATH (the image's /etc/profile); this snippet, written by berth-prepare, puts berth's tools back. Login shells source
		// /etc/profile.d/*.sh after the reset, and zz- sorts last.
		{Name: "etc-overlay", MountPath: ProfileSnippet, SubPath: "zz-berth.sh", ReadOnly: true},
	}
	if mode == config.OverlayVolume {
		volumes = append(volumes, corev1.Volume{Name: "tools", VolumeSource: corev1.VolumeSource{
			Image: &corev1.ImageVolumeSource{Reference: p.OverlayImage, PullPolicy: corev1.PullIfNotPresent}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "tools", MountPath: "/opt/berth-ro", ReadOnly: true})
	}
	if len(p.Tools) > 0 {
		if mode != config.OverlayVolume {
			return nil, fmt.Errorf("tools need the overlay in volume mode (the toolbox is an image volume), not %s", mode)
		}
		if p.ToolboxImage == "" {
			return nil, fmt.Errorf("tools %s asked for, but the policy has no toolbox image", strings.Join(p.Tools, ","))
		}
		volumes = append(volumes, corev1.Volume{Name: ToolboxVol, VolumeSource: corev1.VolumeSource{
			Image: &corev1.ImageVolumeSource{Reference: p.ToolboxImage, PullPolicy: corev1.PullIfNotPresent}}})
		for _, t := range p.Tools {
			if !config.ToolName.MatchString(t) {
				return nil, fmt.Errorf("tool name %q is not valid", t)
			}
			// one mount per tool, so a lease sees only the tools it asked for
			mounts = append(mounts, corev1.VolumeMount{Name: ToolboxVol, MountPath: ToolsRoot + "/" + t, SubPath: toolboxInDir + "/" + t, ReadOnly: true})
		}
	}
	sv, sm := leaseSecretVolumes(p)
	volumes, mounts = append(volumes, sv...), append(mounts, sm...)

	annotations := map[string]string{AnnoAWS: p.AWSProfile}
	if p.Claude != "" {
		annotations[AnnoClaude] = p.Claude
	}
	if p.Sudo {
		annotations[AnnoSudo] = "true"
	}
	if len(p.Tools) > 0 {
		annotations[AnnoTools] = strings.Join(p.Tools, ",")
	}
	// berth-prepare takes the shell and the tools as literal values (it has no access to the pod's annotations); admission checks they equal the annotations
	prepareEnv := []corev1.EnvVar{{Name: "BERTH_LINKS", Value: links.String()}, {Name: "BERTH_WORKDIR", Value: workDir}}
	if p.Shell != "" {
		if !config.ValidShell(p.Shell) {
			return nil, fmt.Errorf("shell %q must be one of %s", p.Shell, strings.Join(config.Shells, ", "))
		}
		annotations[AnnoShell] = p.Shell
		prepareEnv = append(prepareEnv, corev1.EnvVar{Name: "BERTH_SHELL", Value: p.Shell})
	}
	if len(p.Tools) > 0 {
		prepareEnv = append(prepareEnv, corev1.EnvVar{Name: "BERTH_TOOLS", Value: strings.Join(p.Tools, ",")})
	}
	rootInit := &corev1.SecurityContext{RunAsUser: ptr.To(int64(0))}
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
				Name: InitOverlay, Image: p.OverlayImage, ImagePullPolicy: corev1.PullIfNotPresent,
				Command:         OverlayInitCommand,
				Env:             []corev1.EnvVar{{Name: "BERTH_SUDO", Value: sudo}, {Name: "BERTH_MODE", Value: mode}},
				SecurityContext: rootInit,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: q("10m"), corev1.ResourceMemory: q("16Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: q("1"), corev1.ResourceMemory: q("512Mi")},
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "berth", MountPath: "/opt/berth"}},
			}, {
				Name: InitPrepare, Image: p.Image, ImagePullPolicy: corev1.PullIfNotPresent,
				Command:         OverlayPrepareCommand,
				Env:             prepareEnv,
				SecurityContext: rootInit,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: q("10m"), corev1.ResourceMemory: q("16Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: q("500m"), corev1.ResourceMemory: q("256Mi")},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: "berth", MountPath: "/opt/berth", ReadOnly: true},
					{Name: "etc-overlay", MountPath: "/etc-overlay"},
					{Name: "home", MountPath: "/home/runner"},
					{Name: "docker-data", MountPath: "/home/runner/.local/share/docker"},
					{Name: "work", MountPath: workDir},
				},
			}},
			Containers: []corev1.Container{{
				Name: Container, Image: p.Image, ImagePullPolicy: corev1.PullIfNotPresent,
				Command: OverlayMainCommand,
				Env:     env,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: q(reqCPU), corev1.ResourceMemory: q(reqMem)},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: q(string(tier.CPU)), corev1.ResourceMemory: q(string(tier.Memory))},
				},
				SecurityContext: &corev1.SecurityContext{
					RunAsUser:                ptr.To(int64(1001)), // never root: the overlay's start scripts run as the lease user
					RunAsGroup:               ptr.To(int64(1001)),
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
