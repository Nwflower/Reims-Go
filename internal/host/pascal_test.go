package host

import "testing"

func TestIsPascalGPU(t *testing.T) {
	cases := []struct {
		name string
		gpu  GPUInfo
		want bool
	}{
		{
			name: "GTX 1070 Max-Q (10de:1ba1)",
			gpu:  GPUInfo{Name: "NVIDIA GeForce GTX 1070 with Max-Q Design", VendorID: "10de", DeviceID: "1ba1"},
			want: true,
		},
		{
			name: "GTX 1080 (10de:1b80)",
			gpu:  GPUInfo{Name: "NVIDIA GeForce GTX 1080", VendorID: "10de", DeviceID: "1b80"},
			want: true,
		},
		{
			name: "GTX 1050 Ti (10de:1c82)",
			gpu:  GPUInfo{Name: "NVIDIA GeForce GTX 1050 Ti", VendorID: "10de", DeviceID: "1c82"},
			want: true,
		},
		{
			name: "GT 1030 (10de:1d01)",
			gpu:  GPUInfo{Name: "NVIDIA GeForce GT 1030", VendorID: "10de", DeviceID: "1d01"},
			want: true,
		},
		{
			name: "Tesla P100 (10de:15f0)",
			gpu:  GPUInfo{Name: "Tesla P100-PCIE-16GB", VendorID: "10de", DeviceID: "15f0"},
			want: true,
		},
		{
			name: "uppercase IDs",
			gpu:  GPUInfo{Name: "NVIDIA GeForce GTX 1060", VendorID: "10DE", DeviceID: "1C03"},
			want: true,
		},
		{
			name: "RTX 3080 is Ampere",
			gpu:  GPUInfo{Name: "NVIDIA GeForce RTX 3080", VendorID: "10de", DeviceID: "2206"},
			want: false,
		},
		{
			name: "RTX 4070 Ti is Ada",
			gpu:  GPUInfo{Name: "NVIDIA GeForce RTX 4070 Ti", VendorID: "10de", DeviceID: "2782"},
			want: false,
		},
		{
			name: "AMD is not NVIDIA",
			gpu:  GPUInfo{Name: "AMD Radeon RX 580", VendorID: "1002", DeviceID: "67df"},
			want: false,
		},
		{
			name: "a name alone still tells a GTX 10",
			gpu:  GPUInfo{Name: "NVIDIA GeForce GTX 1060 6GB"},
			want: true,
		},
		{
			name: "an unknown NVIDIA device is not Pascal",
			gpu:  GPUInfo{Name: "NVIDIA Device"},
			want: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := IsPascalGPU(c.gpu); got != c.want {
				t.Errorf("IsPascalGPU(%+v) = %v, want %v", c.gpu, got, c.want)
			}
		})
	}
}
