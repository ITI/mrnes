package mrnes

// desc-map.go holds structs, methods, and data structures used to define and then
// access mapping of a pces model's computational pattern function instances to
// CPUs in the underlaying mrnes computer and network model

import (
	"encoding/json"
	"gopkg.in/yaml.v3"
	"os"
    "net"
	"path"
    "fmt"
)

// IPTables holds dictionaries that connect references to IP and CIDR addresses
// from external space to simulation space, and to simulation objects
type IPTables struct {
	NameByIntIP   map[string]string     // given an internal IP address, yield the name of the device whose interface holds it
	NameByExtIP   map[string]string     // given an external IP address, yield the name of the device whose interface holds it 
	NameByIntCIDR map[string]string     // given an internal CIDR code, yield the name of the network mapped to that code
	NameByExtCIDR map[string]string     // given an external CIDR code, yield the name of the network mapped to that code
    IntIPByExtIP  map[string]string     // given an external IP address, yield the internal IP address it maps to
    ExtIPByIntIP  map[string]string     // given an external IP address, yield the internal IP address it maps to
    IntCIDRByExtCIDR  map[string]string // given an extern CIDR address, yield the internal CIDR address it maps to
}

// createIPTables is a constructor for IPTables, built from information
// contained in the input IPMap dictionary
func createIPTables(ipm *IPMap) *IPTables {
	ipt := new(IPTables)
	ipt.NameByIntIP      = make(map[string]string)
	ipt.NameByExtIP      = make(map[string]string)
	ipt.NameByIntCIDR    = make(map[string]string)
	ipt.NameByExtCIDR    = make(map[string]string)
    ipt.IntIPByExtIP     = make(map[string]string)
    ipt.ExtIPByIntIP     = make(map[string]string)
    ipt.IntCIDRByExtCIDR = make(map[string]string)

	for _, devMap := range ipm.Devices {
		if len(devMap.IntIP) > 0 {
			ipt.NameByIntIP[devMap.IntIP] = devMap.Device

            // find the interface on this device that faces the network named
            // and create an IP reference
            device := TopoDevByName[devMap.Device]
            for _, intrfc := range device.DevIntrfcs() {
                if intrfc.Faces.Name == devMap.Network {
                    intrfc.IP, _ = net.ResolveIPAddr("ip", devMap.IntIP) 
                }
            }
		}

        // a device map does not have to have an external IP address, but if present
		if len(devMap.ExtIP) > 0 {
			ipt.NameByExtIP[devMap.ExtIP] = devMap.Device
            ipt.IntIPByExtIP[devMap.ExtIP] = devMap.IntIP
            ipt.ExtIPByIntIP[devMap.IntIP] = devMap.ExtIP
		}
	}

    // mark the networkStruct structs with CIDR codes if present in the IPMap
	for _, netMap := range ipm.Networks {
		if len(netMap.IntCIDR) > 0 {
			ipt.NameByIntCIDR[netMap.IntCIDR] = netMap.Network
            _, ipNet, err := net.ParseCIDR(netMap.IntCIDR)
            NetworkByName[netMap.Network].CIDR = *ipNet
            if err != nil {
                panic(fmt.Errorf("error parsing internal CIDR %s for network %s", 
                    netMap.IntCIDR, netMap.Network)) 
            }
		}

        // a network in the IPMap does not have to have an external CIDR representation
		if len(netMap.ExtCIDR) > 0 {
			ipt.NameByExtCIDR[netMap.ExtCIDR] = netMap.Network
            ipt.IntCIDRByExtCIDR[netMap.ExtCIDR] = netMap.IntCIDR
		}
	}
	return ipt
}

// DeviceIP describes the IP information for a device whose name is given
type DeviceIP struct {
	Device string   `json:"device" yaml:"device"`
	IntIP string    `json:"intIP"  yaml:"intIP"`
	ExtIP string    `json:"extIP"  yaml:"extIP"`
	Network string  `json:"network" yaml:"network"`
}

// NetworkCIDR describes the CIDR inforation for a network whoe name is given
type NetworkCIDR struct {
	Network string  `json:"network" yaml:"network"`
	IntCIDR string  `json:"intCIDR" yaml:"intCIDR"`
	ExtCIDR string  `json:"extCIDR" yaml:"extCIDR"`
}

// FeedParams holds characteristics of a feed, is read in from an input yaml file
type FeedParams struct {
	Active   int32      `json:"active" yaml:"active"`
    Dilation float64    `json:"dilation" yaml:"dilation"`
    Name     string     `json:"name" yaml:"name"`
    SrcSpec  string     `json:"srcspec" yaml:"srcspec"`
    SrcType  string     `json:"srctype" yaml:"srctype"`
    Start    float64    `json:"start" yaml:"start"`
    Time     string     `json:"time" yaml:"time"`
}


// DeviceIPSlice holds a list of DeviceIP structs
type DeviceIPSlice []DeviceIP

// NetworkCIDRSlice holds a list of NetworkCIDR structs
type NetworkCIDRSlice []NetworkCIDR

// FeedParamSlice holds a list of FeedParams structs
type FeedParamSlice []FeedParams

// IPMap is a structure holding lists of devices, networks, and feeds. 
// Is intialized by reading in an input file ipmap.yaml (typically)
type IPMap struct {
	Devices   DeviceIPSlice	     `json:"devices" yaml:"devices"`
	Networks  NetworkCIDRSlice   `json:"networks" yaml:"networks"`		
    Feeds     FeedParamSlice     `json:"feeds" yaml:"feeds"`
}

// CreateIPMap is a constructor.
func CreateIPMap() *IPMap {
	ipm := new(IPMap)
	ipm.Devices = make([]DeviceIP,0)
	ipm.Networks = make([]NetworkCIDR,0)
	return ipm 
}

// AddDeviceIP can be used if the ipmap table is being built by code rather than being read in from file
func (ipm *IPMap) AddDeviceIP(device, intIP, extIP, network string) {
	deviceIP := new(DeviceIP)
	deviceIP.Device = device
	deviceIP.IntIP  = intIP
	deviceIP.ExtIP  = extIP
	deviceIP.Network = network
	ipm.Devices = append(ipm.Devices, *deviceIP)
}

// AddNetworkCIDR can be used if the ipmap table is being built by code rather than being read in
func (ipm *IPMap) AddNetworkCIDR(network, intCIDR, extCIDR string) {
	nd := new(NetworkCIDR)
	nd.Network = network
	nd.IntCIDR  = intCIDR
	nd.ExtCIDR  = extCIDR
	ipm.Networks = append(ipm.Networks, *nd)
}

// WriteToFile stores the IPMap struct to the file whose name is given.
// Serialization to json or to yaml is selected based on the extension of this name.
func (ipm *IPMap) WriteToFile(filename string) error {
	pathExt := path.Ext(filename)
	var bytes []byte
	var merr error = nil

	if pathExt == ".yaml" || pathExt == ".YAML" || pathExt == ".yml" {
		bytes, merr = yaml.Marshal(*ipm)
	} else if pathExt == ".json" || pathExt == ".JSON" {
		bytes, merr = json.MarshalIndent(*ipm, "", "\t")
	}

	if merr != nil {
		panic(merr)
	}

	f, cerr := os.Create(filename)
	if cerr != nil {
		panic(cerr)
	}
	_, werr := f.WriteString(string(bytes[:]))
	if werr != nil {
		panic(werr)
	}
	f.Close()

	return werr
}

// ReadIPMap deserializes a byte slice holding a representation of an IPMap struct.
// If the input argument of dict (those bytes) is empty, the file whose name is given is read
// to acquire them.  A deserialized representation is returned, or an error if one is generated
// from a file read or the deserialization.
func ReadIPMap(filename string, useYAML bool, dict []byte) (*IPMap, error) {
	var err error

	// if the dict slice of bytes is empty we get them from the file whose name is an argument
	if len(dict) == 0 {
		dict, err = os.ReadFile(filename)
		if err != nil {
			return nil, err
		}
	}

	example := IPMap{}

	if useYAML {
		err = yaml.Unmarshal(dict, &example)
	} else {
		err = json.Unmarshal(dict, &example)
	}

	if err != nil {
        fmt.Print(err)
		return nil, err
	}

	return &example, nil
}
