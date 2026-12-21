package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/madhank93/homelab/config"
	"github.com/muhlba91/pulumi-proxmoxve/sdk/v8/go/proxmoxve"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// DeployLabsVM creates a Debian VM for learning-labs on real KVM: CPU type host
// for nested Firecracker, scsi0 for the OS and an empty scsi1 that learning-labs
// turns into the ZFS pool. Not protected; `destroy` removes it. Each stack owns
// its own image file so destroying one never deletes the other's.
func DeployLabsVM(ctx *pulumi.Context, lcfg config.LabsVM, imageResource, imageFile string) error {
	provider, err := NewProxmoxProvider(ctx)
	if err != nil {
		return err
	}
	node := config.C.Proxmox.NodeName

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	pubKey, err := os.ReadFile(filepath.Join(home, ".ssh", "id_ed25519.pub")) //nolint:gosec // operator's own SSH key under $HOME
	if err != nil {
		return fmt.Errorf("read SSH public key: %w", err)
	}

	image, err := DownloadImage(ctx, provider, imageResource, node,
		lcfg.ImageURL, imageFile, "")
	if err != nil {
		return err
	}

	prefix := strings.Split(config.C.Cluster.Subnet, "/")[1]
	vm, err := proxmoxve.NewVmLegacy(ctx, lcfg.Name, &proxmoxve.VmLegacyArgs{
		NodeName: pulumi.String(node),
		Name:     pulumi.String(lcfg.Name),
		Cpu: &proxmoxve.VmLegacyCpuArgs{
			Cores: pulumi.Int(lcfg.Cores),
			Type:  pulumi.String("host"),
		},
		Memory: &proxmoxve.VmLegacyMemoryArgs{
			Dedicated: pulumi.Int(lcfg.Memory),
			Floating:  pulumi.Int(lcfg.Balloon),
		},
		Disks: proxmoxve.VmLegacyDiskArray{
			proxmoxve.VmLegacyDiskArgs{
				Interface:   pulumi.String("scsi0"),
				DatastoreId: pulumi.String("local-lvm"),
				FileId:      image.ID(),
				Size:        pulumi.Int(lcfg.OSDisk),
				Iothread:    pulumi.Bool(true),
				Discard:     pulumi.String("on"),
			},
			proxmoxve.VmLegacyDiskArgs{
				Interface:   pulumi.String("scsi1"),
				DatastoreId: pulumi.String("local-lvm"),
				Size:        pulumi.Int(lcfg.ZFSDisk),
				Iothread:    pulumi.Bool(true),
				Discard:     pulumi.String("on"),
			},
		},
		BootOrders:   pulumi.StringArray{pulumi.String("scsi0")},
		ScsiHardware: pulumi.String("virtio-scsi-single"),
		OperatingSystem: proxmoxve.VmLegacyOperatingSystemArgs{
			Type: pulumi.String("l26"),
		},
		NetworkDevices: proxmoxve.VmLegacyNetworkDeviceArray{
			proxmoxve.VmLegacyNetworkDeviceArgs{
				Model:  pulumi.String("virtio"),
				Bridge: pulumi.String("vmbr0"),
			},
		},
		SerialDevices: proxmoxve.VmLegacySerialDeviceArray{
			proxmoxve.VmLegacySerialDeviceArgs{Device: pulumi.String("socket")},
		},
		Initialization: &proxmoxve.VmLegacyInitializationArgs{
			IpConfigs: proxmoxve.VmLegacyInitializationIpConfigArray{
				proxmoxve.VmLegacyInitializationIpConfigArgs{
					Ipv4: &proxmoxve.VmLegacyInitializationIpConfigIpv4Args{
						Address: pulumi.String(lcfg.IP + "/" + prefix),
						Gateway: pulumi.String(config.C.Cluster.Router),
					},
				},
			},
			Dns: &proxmoxve.VmLegacyInitializationDnsArgs{
				Servers: pulumi.ToStringArray(config.C.Cluster.Nameservers),
			},
			UserAccount: &proxmoxve.VmLegacyInitializationUserAccountArgs{
				Username: pulumi.String("debian"),
				Keys:     pulumi.StringArray{pulumi.String(strings.TrimSpace(string(pubKey)))},
			},
		},
	}, pulumi.Provider(provider))
	if err != nil {
		return err
	}

	ctx.Export("vmId", vm.VmId)
	ctx.Export("ssh", pulumi.String("ssh debian@"+lcfg.IP))
	return nil
}
