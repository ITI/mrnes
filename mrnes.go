package mrnes

import (
	"fmt"
	"github.com/iti/evt/evtm"
	"github.com/iti/evt/vrtime"
	"github.com/iti/rngstream"
    "path/filepath"
	"math"
	"path"
	"sort"
	"strings"
	"strconv"
	"slices"
)


// OpExecDesc holds data describing the time required to perform a device operation,
// depending on the device's interface bandwidths and the length of the packet used
// in the measurement
type OpExecDesc struct {
	execTime, bndwdth float64
	pcktLen           int
}

// devOpExecTimeTbl holds the execution time descriptions for operations
// on routers and switches.
// Highest order index is the operation type (e.g., 'route', 'switch')
// Next order index is the model of the device, which points to a list
// of measurements that may vary in packet length and device interface bandwidth
var devOpExecTimeTbl map[string]map[string][]OpExecDesc 

// operations done at the interface have access to the interface
// structure, the network message, the current simulation time, and the basis execution time.
// Returns the integrated execution time
type IntrfcFuncMethod func(TopoDev, string, *NetworkMsg, float64, float64) float64 

// operations done in the interior of the device have access to the
// device description, the network message, the current simulation time, and the basis execution time.
// Returns the integrated execution time
type DevFuncMethod func(TopoDev, *NetworkMsg, float64, float64) float64

// index into function method maps
type argDesc struct {
	model string
	op    string
}

// DevFuncMethodMap holds pointers to functions that are called in the interior of a device,
// e.g. in place of 'route' or 'switch'
var DevFuncMethodMap map[argDesc]DevFuncMethod = make(map[argDesc]DevFuncMethod)

// IntrfcFuncMethodMap holds pointers to functions that are called as messages pass through interfaces
var IntrfcFuncMethodMap map[argDesc]IntrfcFuncMethod = make(map[argDesc]IntrfcFuncMethod)

// AddDevFuncMethod is called to add a new DevFuncMethod to the global DevFuncMethodMap
func AddDevFuncMethod(model, op string, dom DevFuncMethod) {
	ad := argDesc{ model: model, op: op }
	_, present := DevFuncMethodMap[ad]
	if present {
		fmt.Printf("DevOp method for (%s, %s) already registered\n", model, op)
		return
	}
	DevFuncMethodMap[ad] = dom
}

// AddIntrfcFuncMethod is called to add a new DevFuncMethod to the global DevFuncMethodMap
func AddIntrfcFuncMethod(model, op string, iom IntrfcFuncMethod) {
	ad := argDesc{ model: model, op: op }
	_, present := IntrfcFuncMethodMap[ad]
	if present {
		fmt.Printf("IntrfcOp method for (%s, %s) already registered\n", model, op)
		return
	}
	IntrfcFuncMethodMap[ad] = iom
}

// pointer to event manager shared through all files in mrnes package
var expEvtMgr *evtm.EventManager

// FeedDescList holds a list of descriptors of all the feeds
var FeedDescList []*FeedDesc
var FeedActive bool
var InputDir string

var id2hash map[int]uint32 = make(map[int]uint32)

// QkNetSim is set from the command line, when selected uses 'quick' form of network simulation
var QkNetSim bool = false

// DefaultInt DefaultFloat DefaultBool DefaultStr are dictionaries that hold
// default values for various attributes, indexed by the attribute's name
var DefaultInt = make(map[string]int)
var DefaultFloat = make(map[string]float64)
var DefaultBool = make(map[string]bool)
var DefaultStr = make(map[string]string)

// TaskSchedulerByHostName maps an identifier for the scheduler to the scheduler itself
var TaskSchedulerByHostName map[string]*TaskScheduler = make(map[string]*TaskScheduler)

// AccelSchedulersByHostName maps an identifier for the map of schedulers to the map
var AccelSchedulersByHostName map[string]map[string]*TaskScheduler = make(map[string]map[string]*TaskScheduler)

var u01List []float64
var numU01 int = 10000

var defaultIntrfcBndwdth float64 = 100.0

// DefaultRouteOp and DefaultSwitchOp hold the names of the operations that are used to look up
// route or switch operation costs if no operation is specified
var DefaultRouterOp = "route"
var DefaultSwitchOp = "switch"

// buildDevExecTimeTbl creates a map structure that stores information about
// operations on switches and routers.
//
//	The organization is
//	 map[operation type] -> map[device model] -> list of execution times (including pcktlen and bndwdth)
func buildDevExecTimeTbl(detl *DevExecList) map[string]map[string][]OpExecDesc {
	det := make(map[string]map[string][]OpExecDesc)

	// the device timings are organized in the desc structure as a map indexed by operation type
	// (e.g., "switch", "route")
	for opType, mapList := range detl.Times {

		// initialize the value for map[opType] if needed
		_, present := det[opType]
		if !present {
			det[opType] = make(map[string][]OpExecDesc)
		}

		// loop over all the records in the desc list associated with the dev op, getting and including the
		// device 'model' identifier and the execution time
		bndwdthByModel := make(map[string]float64)

		for _, devExecDesc := range mapList {
			model := devExecDesc.Model
			bndwdth := devExecDesc.Bndwdth
			_, present := bndwdthByModel[model]

			if !present {
				bndwdthByModel[model] = bndwdth
			}

			if math.Abs(bndwdth-bndwdthByModel[model]) > 1e-3 {
				panic(fmt.Errorf("conflicting bndwdths in devOp %s for model %s", opType, model))
			}

			if !(bndwdth > 0.0) {
				bndwdth = 1000.0
			}
			_, present = det[opType][model]
			if !present {
				det[opType][model] = []OpExecDesc{}
			}

			det[opType][model] = append(det[opType][model],
				OpExecDesc{execTime: devExecDesc.ExecTime, pcktLen: devExecDesc.PcktLen, bndwdth: bndwdth})
		}

		// make sure that list is sorted by packet length
		for model := range det[opType] {
			sort.Slice(det[opType][model], func(i, j int) bool { return det[opType][model][i].pcktLen < det[opType][model][j].pcktLen })
		}
	}

	// add default's for "switch" and "route"
	_, present := det["switch"]
	if !present {
		det["switch"] = make(map[string][]OpExecDesc)
	}
	_, present = det["switch"]["default"]
	if !present {
		det["switch"]["default"] = []OpExecDesc{}
	}
	if len(det["switch"]["default"]) == 0 {
		det["switch"]["default"] = append(det["switch"]["default"], OpExecDesc{execTime: 20e-6, pcktLen: 0, bndwdth: defaultIntrfcBndwdth})
	}

	_, present = det["route"]
	if !present {
		det["route"] = make(map[string][]OpExecDesc)
	}
	_, present = det["route"]["default"]
	if !present {
		det["route"]["default"] = []OpExecDesc{}
	}
	if len(det["route"]["default"]) == 0 {
		det["route"]["default"] = append(det["route"]["default"], OpExecDesc{execTime: 100e-6, pcktLen: 0, bndwdth: defaultIntrfcBndwdth})
	}

	return det
}

var devTraceMgr *TraceManager

// MrnesApp is infrastructure for inter-func addressing (including x-compPattern addressing)
type MrnesApp interface {

	// a globally unique name for the application
	GlobalName() string

	// an event handler to call to present a message to an app
	ArrivalFunc() evtm.EventHandlerFunction
}

// NullHandler exists to provide as a link for data fields that call for
// an event handler, but no event handler is actually needed
func NullHandler(evtMgr *evtm.EventManager, context any, msg any) any {
	return nil
}

// LoadTopo reads in a topology configuration file and creates from it internal data
// structures representing the topology.  idCounter starts the enumeration of unique
// topology object names, and traceMgr is needed to log the names and ids of all the topology objects into the trace dictionary
func LoadTopo(topoFile string, idCounter int, traceMgr *TraceManager) error {
	empty := make([]byte, 0)
	ext := path.Ext(topoFile)
	useYAML := (ext == ".yaml") || (ext == ".yml")

	tc, err := ReadTopoCfg(topoFile, useYAML, empty)

	if err != nil {
		return err
	}
	// populate topology data structures that enable reference to the structures just read in
	// initialize NumIDs for generation of unique device/network ids

	NumIDs = idCounter

	// put traceMgr in global variable for reference
	devTraceMgr = traceMgr
	createTopoReferences(tc, traceMgr)
	return nil
}

var fixedCosts map[argDesc]bool = make(map[argDesc]bool)
var serialOp map[argDesc]bool = make(map[argDesc]bool)

// LoadDevExec reads in the device-oriented function timings into
// devOpExecTimeTbl.

// are put into global table devOpExecTimeTbl.  Others will
// have non-empty 'DevOp' entries and these go into devOpTimeTbl
//  In both cases if attribute 'Fixed' is true flag is set in the
// fixedCosts map (indexed by an 'argDesc' struct that captures
// the model and func/op identifier
func LoadDevExec(devExecFile string) error {
	empty := make([]byte, 0)
	ext := path.Ext(devExecFile)
	useYAML := (ext == ".yaml") || (ext == ".yml")
	del, err := ReadDevExecList(devExecFile, useYAML, empty)
	if err != nil {
		return err
	}
	devOpExecTimeTbl = buildDevExecTimeTbl(del)

	for _, mapList := range del.Times {
        for _, entry := range mapList {
            // skip the operation descriptions, leaving the devfunc
			fixed := (entry.Fixed == 1)
			serial := (entry.Serial == 1)
            devmodel := entry.Model
			ad := argDesc{model: devmodel}

            if len(entry.DevFunc) > 0 {
				ad.op = entry.DevFunc 
			} else if len(entry.DevOp) > 0 {
				ad.op = entry.DevOp
			}
		
			if serial { 
				serialOp[ad] = true
			}

			if fixed { 
				fixedCosts[ad] = true
			}
        }
    }         
	return nil
}

// LoadStateParams takes the file names of a 'base' file of performance
// parameters (e.g., defaults) and a 'modify' file of performance parameters
// to merge in (e.g. with higher specificity) and initializes the topology
// elements state structures with these.
func LoadStateParams(base string) error {
	empty := make([]byte, 0)
	ext := path.Ext(base)
	useYAML := (ext == ".yaml") || (ext == ".yml")

	xd, err := ReadExpCfg(base, useYAML, empty)
	if err != nil {
		return err
	}

	// use configuration parameters to initialize topology state
	SetTopoState(xd)
	return nil
}

// LoadIPMap reads in the dictionary from the ipmap dictionary, creates
// an IPTables dictionary to map external IP addresses to those expressed in the simulation model
func LoadIPMap(base string) error {

	// see whether IP map even exists.  No IP map implies no feed
	if len(base) == 0 {
		return nil
	}

	empty := make([]byte, 0)
	ext := path.Ext(base)
	useYAML := (ext == ".yaml") || (ext == ".yml")

	ipm, err := ReadIPMap(base, useYAML, empty)
	if err != nil {
		return err
	}

    // transform the FeedParams dictionaries to FeedDesc dictionaries
    FeedDescList = make([]*FeedDesc,0)
    for _, feedparam := range ipm.Feeds {
        FeedDescList = append(FeedDescList, CreateFeedDesc(&feedparam))
    }

    // for any feed that is reading from a file, pre-pend the input directory path to the file name
    for _, feed := range FeedDescList {
        if feed.SrcType == "file" {
            feed.SrcSpec = filepath.Join(InputDir, feed.SrcSpec)
        }
    }    

	// create the external to internal IP address maps
	ipt := createIPTables(ipm)

    // remember the address maps in the Network Portal
	ActivePortal.IPToName = ipt	
	return nil
}


// BuildExperimentNet bundles the functions of LoadTopo, LoadDevExec, and LoadStateParams
func BuildExperimentNet(evtMgr *evtm.EventManager, dictFiles map[string]string,
	useYAML bool, idCounter int, traceMgr *TraceManager) error {

	expEvtMgr = evtMgr
	topoFile := dictFiles["topo"]
	devExecFile := dictFiles["devExec"]
	baseFile := dictFiles["exp"]

	InitFlowList()

	// load device execution times first so that initialization of
	// topo interfaces get access to device timings
	err1 := LoadDevExec(devExecFile)
	err2 := LoadTopo(topoFile, idCounter, traceMgr)
	err3 := LoadStateParams(baseFile)
	var err4, err5 error 
	empty := make([]byte, 0)
	
	ipFile, present_ip := dictFiles["ipmap"]
	if present_ip && len(ipFile) > 0 { 
        ext := path.Ext(ipFile)
        useYAML := (ext == ".yaml") || (ext == ".yml")
        _, err4 = ReadIPMap(ipFile, useYAML, empty)
    }

	routesFile, present_rt := dictFiles["routes"]
	if present_rt && len(routesFile) > 0 {
        ext := path.Ext(routesFile)
        useYAML := (ext == ".yaml") || (ext == ".yml")
        PlannedRoutes, err5 = ReadRoutesMap(routesFile, useYAML, empty)
    }
	
	bckgrndRNG := rngstream.New("bckgrnd")
	u01List = make([]float64, numU01)
	for idx := 0; idx < numU01; idx++ {
		u01List[idx] = bckgrndRNG.RandU01()
	}

	// StartFlows will create global network portal ActivePortal needed by LoadIPMap
	StartFlows(evtMgr)

	err6 := LoadIPMap(ipFile)

	var err7 error
	if PlannedRoutes != nil {
		err7 = createPlannedRoutes(PlannedRoutes)
	}

	errs := []error{err1, err2, err3, err4, err5, err6, err7}

    // StartFeeds will schedule the feed routines
    StartFeeds(evtMgr) 

	// note that nil is returned if all errors are nil
	return ReportErrs(errs)
}

// FeedDesc holds attributes that describe a PCAP packet feed
type FeedDesc struct {
    Active   bool           // whether the declared feed is actively being used 
    Dilation float64        // a factor that increases ( > 1.0) or decreases ( < 1.0 )time epoches
    Name     string         // some identifier
    SrcType  string         // in {file, unix-socket, net-socket}
    SrcSpec  string         // depends on SrcType.  For file, is file path relative to inputDir.
                            // For unix-socket, is absolute path of file used as socket.
                            // net-socket, is port number (as string)
    Start    float64        // The virtual time ascribed to the first packet in the feed to arrive.
    Time     string         // Arrival time of the packet, in microseconds since Unix epoch
    FirstPcktUnixTime int64   // time since Unix epoch in micro-seconds
    SimRelease chan bool    // used when feed is socket to block simulation advance until 'next' pckt arrival time is known
    FeedRelease chan bool   // used (in principle) to stop the feed
    FileRdr  *filePCAPReader    // when the SrcType is file, a pointer to the corresponding filePCAPReader structure
    SocketRdr *socketPCAPReader // when the SrcType is not file, a pointer to the corresponding socketPCAPReader structure
}

// CreateFeedDesc is a simple constructor making a FeedDesc based on an input FeedParams struct
func CreateFeedDesc(fps *FeedParams) *FeedDesc {
    fd := new(FeedDesc)
    fd.Active   = (fps.Active==1)
    fd.Dilation = fps.Dilation
    fd.Name     = fps.Name
    fd.SrcSpec  = fps.SrcSpec
    fd.SrcType  = fps.SrcType
    fd.Start    = fps.Start
    fd.Time     = fps.Time
    fd.SimRelease   = make(chan bool)
    fd.FeedRelease = make(chan bool)
    return fd
}

// StartFeeds goes through the list of FeedDescs, and for each
// creates eithe a filePCAPReader or socketPCAPReader, depending
// on the source type.  The constructor calls schedule the events
// involved in managing the input feeds
func StartFeeds(evtMgr *evtm.EventManager) {
    for _, feed := range FeedDescList {
        if feed.SrcType == "file" {
            feed.FileRdr = feed.CreateFilePCAPReader(evtMgr)
        } 

        if feed.SrcType == "unix-socket" {
            feed.SocketRdr = feed.CreateSocketPCAPReader(evtMgr, true)
        } 

        if feed.SrcType == "net-socket" {
            feed.SocketRdr = feed.CreateSocketPCAPReader(evtMgr, false)
        }
    }
}

// reorderExpParams is used to put the ExpParameter parameters in
// an order such that the earlier elements in the order have broader
// range of attributes than later ones that apply to the same configuration element.
// This is entirely the same idea as is the approach of choosing a routing rule that has the
// smallest subnet range, when multiple rules apply to the same IP address
func reorderExpParams(pL []ExpParameter) []ExpParameter {
	// partition the list into three sublists: wildcard (wc), single (sg), and named (nm).
	// The wildcard elements always appear before any others, and the named elements always
	// appear after all the others.
	wc := []ExpParameter{}
	nm := []ExpParameter{}
	sg := []ExpParameter{}

	// assign wc, sg, or nm based on attribute
	for _, param := range pL {
		assigned := false

		// each parameter assigned to one of three lists
		for _, attrb := range param.Attributes {
			// wildcard list?
			if attrb.AttrbName == "*" {
				wc = append(wc, param)
				assigned = true
				break
				// name list?
			} else if attrb.AttrbName == "name" {
				nm = append(nm, param)
				assigned = true
				break
			}
		}
		// all attributes checked and none whose names are "*" or "name"
		if !assigned {
			sg = append(sg, param)
		}
	}

	// we do further rearrangement to bring identical elements together for detection and cleanup.
	// The wild card entries are identical in the ParamObj and Attribute fields, so order them based on the parameter.
	sort.Slice(wc, func(i, j int) bool { return wc[i].Param < wc[j].Param })

	// sort the sg elements by (Attribute, Param) key
	sort.Slice(sg, func(i, j int) bool {
		compared := CompareAttrbs(sg[i].Attributes, sg[j].Attributes)
		switch compared {
		case -1:
			return true
		case 1:
			return false
		default:
			return false
		}
	})

	// sort the named elements by the (Attribute, Param) key
	sort.Slice(nm, func(i, j int) bool {
		compared := CompareAttrbs(nm[i].Attributes, nm[j].Attributes)
		if compared == -1 {
			return true
		} else if compared == 1 {
			return false
		}

		/*
			if nm[i].Attribute < nm[j].Attribute {
				return true
			}
			if nm[i].Attribute > nm[j].Attribute {
				return false
			}
		*/
		if nm[i].Param < nm[j].Param {
			return true
		}
		if nm[i].Param > nm[j].Param {
			return false
		}
		return nm[i].Value < nm[j].Value
	})

	// pull them together with wc first, followed by sg, and finally nm
	wc = append(wc, sg...)
	wc = append(wc, nm...)

	// get rid of duplicates
	for idx := len(wc) - 1; idx > 0; idx = idx - 1 {
		if wc[idx].Eq(&wc[idx-1]) {
			wc = append(wc[:idx], wc[(idx+1):]...)
		}
	}

	return wc
}

// SetTopoState creates the state structures for the devices before initializing from configuration files
func SetTopoState(expCfg *ExpCfg) {
	SetTopoParameters(expCfg)
}

// SetTopoParameters takes the list of parameter configurations expressed in
// ExpCfg form, turns its elements into configuration commands that may
// initialize multiple objects, includes globally applicable assignments
// and assign these in greatest-to-least application order
func SetTopoParameters(expCfg *ExpCfg) {
	// this call initializes some maps used below
	GetExpParamDesc()

	// defaultParamList will hold initial ExpParameter specifications for
	// all parameter types. Some of these will be overwritten by more
	// specified assignments
	defaultParamList := make([]ExpParameter, 0)

	// set defaults to ensure that every parameter that has to have a value does
	for _, paramObj := range ExpParamObjs {
		for _, param := range ExpParams[paramObj] {
			vs := ""
			switch param {
			case "switch":
				vs = "10e-6"
			case "latency":
				vs = "10e-3"
			case "delay":
				vs = "10e-6"
			case "bandwidth":
				vs = "10"
			case "buffer":
				vs = "100"
			case "capacity":
				vs = "10"
			case "MTU":
				vs = "1560"
			case "trace":
				vs = "false"
            case "detailedflow":
                vs = "false"
			default:
				vs = ""
			}

			if len(vs) > 0 {
				wcAttrb := []AttrbStruct{AttrbStruct{AttrbName: "*", AttrbValue: ""}}
				expParam := ExpParameter{ParamObj: paramObj, Attributes: wcAttrb, Param: param, Value: vs}
				defaultParamList = append(defaultParamList, expParam)
			}
		}
	}

	// separate the parameters into the ParamObj groups they apply to
	endptParams := []ExpParameter{}
	netParams := []ExpParameter{}
	rtrParams := []ExpParameter{}
	swtchParams := []ExpParameter{}
	intrfcParams := []ExpParameter{}
	flowParams := []ExpParameter{}

	for _, param := range expCfg.Parameters {
		switch param.ParamObj {
		case "Endpoint":
			endptParams = append(endptParams, param)
		case "Router":
			rtrParams = append(rtrParams, param)
		case "Switch":
			swtchParams = append(swtchParams, param)
		case "Interface":
			intrfcParams = append(intrfcParams, param)
		case "Network":
			netParams = append(netParams, param)
		case "Flow":
			flowParams = append(flowParams, param)
		default:
			panic("surprise ParamObj")
		}
	}

	// reorder each list to assure the application order of most-general-first, and remove duplicates
	endptParams = reorderExpParams(endptParams)
	rtrParams = reorderExpParams(rtrParams)
	swtchParams = reorderExpParams(swtchParams)
	intrfcParams = reorderExpParams(intrfcParams)
	netParams = reorderExpParams(netParams)
	flowParams = reorderExpParams(flowParams)

	// concatenate defaultParamList and these lists.  Note that this places the defaults
	// we created above before any defaults read in from file, so that if there are conflicting
	// default assignments the one the user put in the startup file will be applied after the
	// default default we create in this program
	orderedParamList := append(defaultParamList, endptParams...)
	orderedParamList = append(orderedParamList, rtrParams...)
	orderedParamList = append(orderedParamList, swtchParams...)
	orderedParamList = append(orderedParamList, intrfcParams...)
	orderedParamList = append(orderedParamList, netParams...)
	orderedParamList = append(orderedParamList, flowParams...)

	// get the names of all network objects, separated by their network object type
	switchList := []paramObj{}
	for _, swtch := range SwitchDevByID {
		switchList = append(switchList, swtch)
	}

	routerList := []paramObj{}
	for _, router := range RouterDevByID {
		routerList = append(routerList, router)
	}

	endptList := []paramObj{}
	for _, endpt := range EndptDevByID {
		endptList = append(endptList, endpt)
	}

	netList := []paramObj{}
	for _, net := range NetworkByID {
		netList = append(netList, net)
	}

	flowList := []paramObj{}
	for _, flow := range FlowByID {
		flowList = append(flowList, flow)
	}

	intrfcList := []paramObj{}
	for _, intrfc := range IntrfcByID {
		intrfcList = append(intrfcList, intrfc)
	}

	// go through the sorted list of parameter assignments, more general before more specific

	for _, param := range orderedParamList {
		// create a list that limits the objects to test to those that have required type
		var testList []paramObj

		switch param.ParamObj {
		case "Switch":
			testList = switchList
		case "Router":
			testList = routerList
		case "Endpoint":
			testList = endptList
		case "Interface":
			testList = intrfcList
		case "Network":
			testList = netList
		case "Flow":
			testList = flowList
		}

		testObjType := param.ParamObj

		// for every object in the constrained list test whether the attributes match.
		// Observe that
		//	 - * denotes a wild card
		//   - a set of attributes all of which need to be matched by the object
		//     is expressed as a comma-separated list
		//   - If a name "Fred" is given as an attribute, what is specified is "name%%Fred"
		for _, testObj := range testList {
			// separate out the items in a comma-separated list

			matched := true
			for _, attrb := range param.Attributes {
				attrbName := attrb.AttrbName
				attrbValue := attrb.AttrbValue

				// wild card means set.  Should be the case that if '*' is present
				// there is nothing else, but '*' overrides all
				if attrbName == "*" {
					matched = true
					defaultName := testObjType + "-" + attrbName
					defaultValue, defaultTypes := stringToValueStruct(attrbValue)
					for _, vtype := range defaultTypes {
						switch vtype {
						case "int":
							DefaultInt[defaultName] = defaultValue.intValue
						case "float":
							DefaultFloat[defaultName] = defaultValue.floatValue
						case "bool":
							DefaultBool[defaultName] = defaultValue.boolValue
						case "string":
							DefaultStr[defaultName] = defaultValue.stringValue
						}
					}
					break
				}

				// if any of the attributes don't match we don't match
				if !testObj.matchParam(attrbName, attrbValue) {
					matched = false
					break
				}
			}

			// this object passed the match test so apply the parameter value
			if matched {
				// the parameter value might be a string, or float, or bool.
				// stringToValue figures it out and returns value assignment in vs
				vs, _ := stringToValueStruct(param.Value)
				testObj.setParam(param.Param, vs)
			}
		}
	}
}

// stringToValueStruct takes a string (used in the run-time configuration phase)
// and determines whether it is an integer, floating point, or a string
func stringToValueStruct(v string) (valueStruct, []string) {
	vs := valueStruct{intValue: 0, floatValue: 0.0, stringValue: "", boolValue: false}

	// try conversion to int
	ivalue, ierr := strconv.Atoi(v)
	if ierr == nil {
		vs.intValue = ivalue
		if ivalue == 1 {
			vs.boolValue = true
		}
		vs.floatValue = float64(ivalue)
		return vs, []string{"int", "float"}
	}

	// failing that, try conversion to float
	fvalue, ferr := strconv.ParseFloat(v, 64)
	if ferr == nil {
		vs.floatValue = fvalue
		return vs, []string{"float"}
	}

	// left with it being a string.  See if true, True
	if v == "true" || v == "True" {
		vs.boolValue = true
		return vs, []string{"bool"}
	}

	vs.stringValue = v
	return vs, []string{"string"}
}

// global variables for finding things given an id, or a name
var paramObjByID map[int]paramObj
var paramObjByName map[string]paramObj

var RouterDevByID map[int]*RtrDev
var RouterDevByName map[string]*RtrDev

var EndptDevByID map[int]*EndPtDev
var EndptDevByName map[string]*EndPtDev

var SwitchDevByID map[int]*SwtchDev
var SwitchDevByName map[string]*SwtchDev

var FlowByID map[int]*Flow
var FlowByName map[string]*Flow

var NetworkByID map[int]*networkStruct
var NetworkByName map[string]*networkStruct

var IntrfcByID map[int]*intrfcStruct
var IntrfcByName map[string]*intrfcStruct

var TopoDevByID map[int]TopoDev
var TopoDevByName map[string]TopoDev

var topoGraph map[int][]int

var graphNodeCount int 

func initNewNodeID(start int) {
	graphNodeCount = start
}

func newNodeID() int {
	rtn := graphNodeCount
	graphNodeCount += 1
	return rtn
}

// indices of directedTopoGraph are ids derived from position in directedNodes slide
var directedTopoGraph map[int][]int

// index of the directed node is its identity.  The 'i' component of the intPair is its devID, j is 0 if the source, 1 if dest
var directedNodes map[int]intPair 
var directedNodeType map[int]string

// index is devID, i compoment of intPair is directed id of source, j is directed id of destination
var devIDToDirectedID map[int][]int

var directedIDToDevID map[int]int
var ingressIntrfcIDByIntrfcID map[int]int
var egressIntrfcIDByIntrfcID map[int]int

var NumIDs int = 0

// nxtID creates an id for objects created within mrnes module that are unique among those objects
func nxtID() int {
	NumIDs += 1
	return NumIDs
}

// GetExperimentNetDicts accepts a map that holds the names of the input files used for the network part of an experiment
// creates internal representations of the information they hold, and returns those structs.
func GetExperimentNetDicts(dictFiles map[string]string) (*TopoCfg, *DevExecList, *ExpCfg, *ExpCfg) {
	var tc *TopoCfg
	var del *DevExecList
	var xd, xdx *ExpCfg

	empty := make([]byte, 0)

	var errs []error
	var err error

	var useYAML bool

	ext := path.Ext(dictFiles["topo"])
	useYAML = (ext == ".yaml") || (ext == ".yml")

	tc, err = ReadTopoCfg(dictFiles["topo"], useYAML, empty)
	errs = append(errs, err)

	ext = path.Ext(dictFiles["devExec"])
	useYAML = (ext == ".yaml") || (ext == ".yml")

	del, err = ReadDevExecList(dictFiles["devExec"], useYAML, empty)
	errs = append(errs, err)

	ext = path.Ext(dictFiles["exp"])
	useYAML = (ext == ".yaml") || (ext == ".yml")

	xd, err = ReadExpCfg(dictFiles["exp"], useYAML, empty)
	errs = append(errs, err)

	err = ReportErrs(errs)
	if err != nil {
		panic(err)
	}
	// ensure that the configuration parameters lists are built
	GetExpParamDesc()

	return tc, del, xd, xdx
}

func connectIntrfcs(dtg map[int][]int, dev1IntrfcID, dev2IntrfcID int) {
    // point the dev1IntrfcID interface node to the dev2IntrfcID node
    dev1EgressIntrfcID    := egressIntrfcIDByIntrfcID[ dev1IntrfcID ]
    dev2IngressIntrfcID   := ingressIntrfcIDByIntrfcID[ dev2IntrfcID ]

    _, present3 := dtg[ dev1EgressIntrfcID ]
    if !present3 {
        dtg[ dev1EgressIntrfcID ] = make([]int,0)
    }

	if !slices.Contains(dtg[ dev1EgressIntrfcID ], dev2IngressIntrfcID) {
		dtg[ dev1EgressIntrfcID ] = append(dtg[ dev1EgressIntrfcID ], dev2IngressIntrfcID)
	}
	intrfc, present := IntrfcByID[ dev1EgressIntrfcID ]
	if present { 
		id2hash[ dev1EgressIntrfcID ] = intrfc.HashID
	}
}

// disconnectDirectedIDs removes the IDs of the named interfaces as links 
func disconnectIntrfcs(dtg map[int][]int, dev1Intrfc, dev2Intrfc *intrfcStruct) bool {

	dev1EgressIntrfcID  := egressIntrfcIDByIntrfcID[ dev1Intrfc.Number ]
	dev2IngressIntrfcID := ingressIntrfcIDByIntrfcID[ dev2Intrfc.Number ]

	idx := slices.Index(dtg[ dev1EgressIntrfcID ], dev2IngressIntrfcID)
	if idx > -1 {
		dtg[ dev1EgressIntrfcID ] = append(dtg[ dev1EgressIntrfcID ][:idx],
			dtg[ dev1EgressIntrfcID ][idx+1:]...)
		return true
	}
	return false	
}

// remove the representation of an interface from the directed graph
func rmDirectedIntrfc(dtg map[int][]int, devIntrfcID int) {

	// find the device that holds the interfae
	devID := IntrfcByID[devIntrfcID].Device.DevID()

	// get the directed nodes representing the device
	directedIDs := devIDToDirectedID[devID]
	egressDevID := directedIDs[0]

	// get the ingress and egress representations of the interface
    egressIntrfcID  := egressIntrfcIDByIntrfcID[ devIntrfcID ]
    ingressIntrfcID := egressIntrfcIDByIntrfcID[ devIntrfcID ]

	// remove the nodes represented interface from directed graph
	delete(directedTopoGraph, egressIntrfcID)
	delete(directedTopoGraph, ingressIntrfcID)

	// get rid of the type descriptions for both interface representations
	delete(directedNodeType, ingressIntrfcID)
	delete(directedNodeType, egressIntrfcID)

	// get rid of the connections they express in the directed graph
	delete(directedNodes, ingressIntrfcID)
	delete(directedNodes, egressIntrfcID)

	// get rid of their representation in the lookup
	delete(ingressIntrfcIDByIntrfcID, devIntrfcID)
	delete(egressIntrfcIDByIntrfcID, devIntrfcID)

	// egressDev points to egressIntrfc
	idx := slices.Index(directedTopoGraph[ egressDevID ], egressIntrfcID)
	if idx > -1 {
		directedTopoGraph[ egressDevID ] = append(directedTopoGraph[ egressDevID ][:idx],
			directedTopoGraph[ egressDevID ][idx+1:]...)
	}
} 

// connectIDs remembers the asserted communication linkage between
// devices with given id numbers through modification of the input map tg
func connectIDs(tg map[int][]int, id1, id2, intrfc1, intrfc2 int) {
	if routeStepIntrfcs == nil {
		routeStepIntrfcs = make(map[intPair]intPair)
	}
	// don't save connections to self if offered
	if id1 == id2 {
		return
	}

	// add id2 to id1's list of peers, if not already present
	_, present := tg[id1] 
	if present {
		if !slices.Contains(tg[id1], id2) {
			tg[id1] = append(tg[id1], id2)
		}
	} else {
		tg[id1] = []int{id2}
	}

	// add id1 to id2's list of peers, if not already present
	_, present = tg[id2]
	if present {
		if !slices.Contains(tg[id2], id1) {
			tg[id2] = append(tg[id2], id1)
		}
	} else {
		tg[id2] = []int{id1}
	}

	routeStepIntrfcs[intPair{i: id1, j: id2}] = intPair{i: intrfc1, j: intrfc2}

	id2hash[id1] = TopoDevByID[id1].DevHashID()
	id2hash[id2] = TopoDevByID[id2].DevHashID()
}


// description of a neighbor of a new node:
//   its id
//   the id of the interface to use to connect, if any (0 means none)
type nbrNode struct {
	nbrID int
	intrfcID int
}

type connKeyStruct struct {
	devID1, devID2, netID int
	mode IntrfcType
}

type IntrfcPair struct {
	dev1Intrfc *intrfcStruct
	dev2Intrfc *intrfcStruct
}

var connCache = make(map[connKeyStruct]IntrfcPair)

func JoiningIntrfcs(dev1ID, dev2ID, netID int, intrfcMode IntrfcType) (*intrfcStruct, *intrfcStruct) {
	dev1 := TopoDevByID[ dev1ID ]
	dev2 := TopoDevByID[ dev2ID ]

	var intrfc1, intrfc2 *intrfcStruct
	for _, intrfc := range dev1.DevIntrfcs() {
		if intrfc.Faces.Number == netID && intrfc.Mode == intrfcMode {
			intrfc1 = intrfc
			break
		}
	}
	if intrfc1 == nil {
		panic("failure to find interface")
	}

	for _, intrfc := range dev2.DevIntrfcs() {
		if intrfc.Faces.Number == netID && intrfc.Mode == intrfcMode {
			intrfc2 = intrfc
			break
		}
	}
	if intrfc2 == nil {
		panic("failure to find interface")
	}

	return intrfc1, intrfc2
}

func AddConnection(srcDevID int, dstDevID int, netID int, intrfcMode IntrfcType) {
	// see whether this connection exists already
	connKey := connKeyStruct{devID1:srcDevID, devID2:dstDevID, netID:netID, mode:intrfcMode}
	_, connected := connCache[connKey]

	if connected {
		return
	}

	srcIntrfc, dstIntrfc := JoiningIntrfcs(srcDevID, dstDevID, netID, intrfcMode)
	connCache[connKey] = IntrfcPair{dev1Intrfc: srcIntrfc, dev2Intrfc: dstIntrfc}

	dstIntrfcID  := dstIntrfc.Number
	srcIntrfcID := srcIntrfc.Number

	if intrfcMode == DirectedMode {
		if !slices.ContainsFunc(srcIntrfc.Direct, 
			func(intrfc *intrfcStruct) bool { return intrfc.Number == dstIntrfcID}) {
				srcIntrfc.Direct = append(srcIntrfc.Direct, dstIntrfc)
		}
	
	} else if intrfcMode == NetworkedMode {
		if !slices.ContainsFunc(srcIntrfc.Networked, 
			func(intrfc *intrfcStruct) bool { return intrfc.Number == dstIntrfcID}) {
				srcIntrfc.Networked = append(srcIntrfc.Networked, dstIntrfc)
		}
	}


	// find the directed nodes representing the interfaces
	egressNode  := egressIntrfcIDByIntrfcID[ srcIntrfcID]
	ingressNode := ingressIntrfcIDByIntrfcID[ dstIntrfcID]

	MarkDirectedEdge(connGraph[0], egressNode,  ingressNode, true)
}


func RmConnection(srcDevID int, dstDevID int, netID int, intrfcMode IntrfcType) {
	// see whether this connection exists already
	connKey := connKeyStruct{devID1:srcDevID, devID2:dstDevID, netID:netID, mode:intrfcMode}
	ip, connected := connCache[connKey]

	if !connected {
		return
	}

	srcIntrfc  := ip.dev1Intrfc	
	dstIntrfc  := ip.dev2Intrfc	

	srcIntrfcID := srcIntrfc.Number
	dstIntrfcID := dstIntrfc.Number

	if intrfcMode == DirectedMode {
		idx := slices.IndexFunc(srcIntrfc.Direct, 
			func(intrfc *intrfcStruct) bool { return intrfc.Number == dstIntrfcID}) 
		if idx > -1 {
			srcIntrfc.Direct = append(srcIntrfc.Direct[:idx], srcIntrfc.Direct[idx+1:]...)
		}
	}

	if intrfcMode == NetworkedMode {
		idx := slices.IndexFunc(srcIntrfc.Networked, 
			func(intrfc *intrfcStruct) bool { return intrfc.Number == dstIntrfcID}) 
		if idx > -1 {
			srcIntrfc.Networked = append(srcIntrfc.Networked[:idx], srcIntrfc.Networked[idx+1:]...)
		}
	}
	
	// invalidate routes that use this connection
	cancelRoutesOnEdge(srcIntrfcID, dstIntrfcID)

	delete(connCache, connKey)
 
	// find the directed nodes representing the interfaces
	egressNode  := egressIntrfcIDByIntrfcID[ srcIntrfc.Number ]
	ingressNode := ingressIntrfcIDByIntrfcID[ dstIntrfc.Number ]

	MarkDirectedEdge(connGraph[0], egressNode,  ingressNode, false)
	MarkDirectedEdge(connGraph[1], ingressNode, egressNode, false)
}

func MarkDirectedEdge(GF map[int][]Edge, egressNode, ingressNode int, value bool) {
	edges, present := GF[ egressNode ]

	//fmt.Printf("Marking directed edge %d -> %d by %v\n", egressNode, ingressNode, value)

	if !present {
		panic("1. sought directed egress interface node not found")
	}

	for _, edge := range edges {
		if edge.to == ingressNode {
			edge.Active = value
			return	
		}
	}

	// create an edge an set it active
	newEdge := Edge{to: ingressNode, weight: 1.0, Active: true}
	GF[ egressNode ] = append(GF[ egressNode ], newEdge )		
}


func rmEdgeIntrfcs(homeIntrfc, nbrIntrfc *intrfcStruct, iType IntrfcType) bool {
	success := rmEdgeIntrfcHome(homeIntrfc, nbrIntrfc, iType)
	if !success {
		return false
	}
	return rmEdgeIntrfcHome(nbrIntrfc, homeIntrfc, iType)
}

// rmConnection removes links and nodes associated with the directed graph
// by removing the connection between the two input interfaces, the 'home' one
// and the 'nbr' one.
func rmConnection(itype IntrfcType, homeIntrfc, nbrIntrfc *intrfcStruct) bool {
	homeDev    := homeIntrfc.Device
	homeDevID  := homeDev.DevID()

	nbrIntrfcID := nbrIntrfc.Number

	netID := homeIntrfc.Faces.Number
	if netID != nbrIntrfc.Faces.Number {
		panic("conflicting interfaces involved in rmConnection")
	}

	// disconnect interfaces between devices
	success := disconnectIntrfcs(directedTopoGraph, homeIntrfc, nbrIntrfc)
	if !success {
		return false
	}

	// if the interface is a Direct one it is dedicated to the connection and so will be removed.
	rmHomeIntrfc  := itype == DirectedMode

	// if a Networked connection, look to remove peer from networked list
	if itype == NetworkedMode {
		// will change 'found' to true when the home interface of interest is found on the device
		found := false

		// look at the home device's interfaces for nbrIntrfc
		for _, intrfc := range homeDev.DevIntrfcs() {

			// previous pass picked up the interface of interest
			if found {
				break
			}
			// the interface of interest must face network with ID netID
			if intrfc.Faces.Number != netID {
				continue
			}

			for idx, peer := range intrfc.Networked {
				if peer.Number == nbrIntrfcID {
					// remove the element at position idx
					intrfc.Networked = append(intrfc.Networked[:idx], intrfc.Networked[idx+1:]...)

					// if we've left the Networked slice empty we take the interface away
					rmHomeIntrfc = (len(intrfc.Networked) == 0)
					found = true
					break
				}
			}
		}
	}
	// rmHomeIntrfc will tell us whether we need to remove the interface from the device, 
	// and the directed interfaces from the directed graph

	// when we are to remove the home interface	
	if rmHomeIntrfc {
		// remove home interface from the device
		success := homeDev.DevRmIntrfc( homeIntrfc )
		if !success {
			return false
		}	
		// get the directed node associated with homeDev node on the source side
		directedIDs := devIDToDirectedID[ homeDevID ]
		egressDevID := directedIDs[0]

		egressIntrfcID  := egressIntrfcIDByIntrfcID[ homeIntrfc.Number ]
		ingressIntrfcID  := ingressIntrfcIDByIntrfcID[ homeIntrfc.Number ]

		// remove the directed interface nodes assocated with the removed interface
		// removing the nodes removes the lists of edges maintained by directedTopoGraph
		delete(directedTopoGraph, ingressIntrfcID)
		delete(directedTopoGraph, egressIntrfcID)

		// the nbr side ingress interface node points to the egressIntrfc.  Delete that edge
		nbrIngressID := ingressIntrfcIDByIntrfcID[ nbrIntrfc.Number ]
		idx := slices.Index(directedTopoGraph[ nbrIngressID ], egressIntrfcID)
		if idx > - 1 {
			directedTopoGraph[ nbrIngressID ] = append(directedTopoGraph[ nbrIngressID ][:idx],
				directedTopoGraph[ nbrIngressID ][idx+1:]...)
		}

		// the directed egress node points to egressIntrfcID, so get rid of that
		idx = slices.Index(directedTopoGraph[ egressDevID ], egressIntrfcID)
		if idx > -1 {
			directedTopoGraph[ egressDevID ] = append(directedTopoGraph[ egressDevID ][:idx], 
				directedTopoGraph[ egressDevID ][idx+1:]...)
		}
	}
	return true
}

func addDirectedIntrfcs(devID int, intrfc *intrfcStruct) {
	// get the source and destination directed nodes associated with this devNodeID
	directedIDs := devIDToDirectedID[ devID ]
	egressDevID := directedIDs[0]
	ingressDevID := directedIDs[1]
	ingressIntrfcID := newNodeID()

	devName := TopoDevByID[ devID ].DevName()
	intrfcName := intrfc.Name

	// have the interface node hold the directed ID of the destination.
	// j coordinate is 2 to indicate an ingress interface node
	ingressIntrfc := intPair{i:ingressDevID, j:2}

	directedNodeType[ ingressIntrfcID ] = fmt.Sprintf("device %s ingress intrfc %s", devName, intrfcName)
	directedNodes[ ingressIntrfcID ]  = ingressIntrfc
	directedTopoGraph[ ingressIntrfcID ] = []int{ingressDevID}  // intrfc points to destination endpoint node

	//fmt.Printf("%d : DTG ingress intrfc %s\n", ingressIntrfcID, intrfcName)
	//fmt.Printf("intrfc %s, %d -> %d\n", intrfcName, ingressIntrfcID, ingressDevID)

	egressIntrfcID := newNodeID()
	egressIntrfc := intPair{i:egressDevID, j:3}

	directedNodeType[ egressIntrfcID ] = fmt.Sprintf("device %s egress intrfc", devName )
	directedNodes[ egressIntrfcID ]  = egressIntrfc

	directedTopoGraph[ egressDevID ] = append( directedTopoGraph[ egressDevID ], egressIntrfcID )
	directedTopoGraph[ egressIntrfcID ] = []int{}

	//fmt.Printf("%d : DTG egress intrfc %s\n", egressIntrfcID, intrfcName)
	//fmt.Printf("intrfc %s, %d -> %d\n", intrfc.Name, egressDevID, egressIntrfcID)

	ingressIntrfcIDByIntrfcID[ intrfc.Number ] = ingressIntrfcID 
	egressIntrfcIDByIntrfcID[ intrfc.Number ]  = egressIntrfcID 
}

// createTopoReferences reads from the input TopoCfg file to create references
func createTopoReferences(topoCfg *TopoCfg, tm *TraceManager) {
	// initialize the maps and slices used for object lookup
	TopoDevByID = make(map[int]TopoDev)
	TopoDevByName = make(map[string]TopoDev)

	paramObjByID = make(map[int]paramObj)
	paramObjByName = make(map[string]paramObj)

	EndptDevByID = make(map[int]*EndPtDev)
	EndptDevByName = make(map[string]*EndPtDev)

	SwitchDevByID = make(map[int]*SwtchDev)
	SwitchDevByName = make(map[string]*SwtchDev)

	RouterDevByID = make(map[int]*RtrDev)
	RouterDevByName = make(map[string]*RtrDev)

	NetworkByID = make(map[int]*networkStruct)
	NetworkByName = make(map[string]*networkStruct)

	FlowByID = make(map[int]*Flow)
	FlowByName = make(map[string]*Flow)

	IntrfcByID = make(map[int]*intrfcStruct)
	IntrfcByName = make(map[string]*intrfcStruct)

	topoGraph = make(map[int][]int)
    directedTopoGraph = make(map[int][]int)
    directedNodes = make(map[int]intPair)
    directedNodeType = make(map[int]string)
    devIDToDirectedID = make(map[int][]int)
    directedIDToDevID = make(map[int]int)
    ingressIntrfcIDByIntrfcID = make(map[int]int)
    egressIntrfcIDByIntrfcID = make(map[int]int)

	// fetch the router	descriptions
	for _, rtr := range topoCfg.Routers {
		// create a runtime representation from its desc representation
		rtrDev := createRouterDev(&rtr)

		// get name and id
		rtrName := rtrDev.RouterName
		rtrID := rtrDev.RouterID

		// add rtrDev to TopoDev map

		// save rtrDev for lookup by Id and Name

		// for TopoDev interface
		addTopoDevLookup(rtrID, rtrName, rtrDev)
		RouterDevByID[rtrID] = rtrDev
		RouterDevByName[rtrName] = rtrDev

		// for paramObj interface
		paramObjByID[rtrID] = rtrDev
		paramObjByName[rtrName] = rtrDev

		// store id -> name for trace
		tm.AddName(rtrID, rtrName, "router")
	}

	// fetch the switch descriptions
	for _, swtch := range topoCfg.Switches {
		// create a runtime representation from its desc representation
		switchDev := createSwitchDev(&swtch)

		// get name and id
		switchName := switchDev.SwitchName
		switchID := switchDev.SwitchID

		// save switchDev for lookup by Id and Name

		// for TopoDev interface
		addTopoDevLookup(switchID, switchName, switchDev)
		SwitchDevByID[switchID] = switchDev
		SwitchDevByName[switchName] = switchDev

		// for paramObj interface
		paramObjByID[switchID] = switchDev
		paramObjByName[switchName] = switchDev

		// store id -> name for trace
		tm.AddName(switchID, switchName, "switch")
	}

	// fetch the endpt descriptions
	for _, endpt := range topoCfg.Endpts {
		// create a runtime representation from its desc representation
		endptDev := createEndptDev(&endpt)
		endptDev.initTaskScheduler()

		// get name and id
		endptName := endptDev.EndptName
		endptID := endptDev.EndptID

		// save endptDev for lookup by Id and Name

		// for TopoDev interface
		addTopoDevLookup(endptID, endptName, endptDev)
		EndptDevByID[endptID] = endptDev
		EndptDevByName[endptName] = endptDev

		// for paramObj interface
		paramObjByID[endptID] = endptDev
		paramObjByName[endptName] = endptDev

		// store id -> name for trace
		tm.AddName(endptID, endptName, "endpt")
	}

	// fetch the network descriptions
	for _, netDesc := range topoCfg.Networks {
		// create a runtime representation from its desc representation
		net := createNetworkStruct(&netDesc)

		// save pointer to net accessible by id or name
		NetworkByID[net.Number] = net
		NetworkByName[net.Name] = net

		// for paramObj interface
		paramObjByID[net.Number] = net
		paramObjByName[net.Name] = net

		// store id -> name for trace
		tm.AddName(net.Number, net.Name, "network")

		// add pointer to networkStruct for every device
		// the network names
		for _, endptName := range netDesc.Endpts {
			endpt := EndptDevByName[endptName]
			endpt.EndptNets = append(endpt.EndptNets, net)
		}

		for _, routerName := range netDesc.Routers {
			router := RouterDevByName[routerName]
			router.RouterNets = append(router.RouterNets, net)
		}

		for _, switchName := range netDesc.Switches {
			swtch := SwitchDevByName[switchName]
			swtch.SwitchNets = append(swtch.SwitchNets, net)
		}
	}

	// include lists of interfaces for each device
	for _, rtrDesc := range topoCfg.Routers {
		for _, intrfc := range rtrDesc.Interfaces {

			// create a runtime representation from its desc representation
			is := createIntrfcStruct(&intrfc)

			// for paramObj interface
			paramObjByID[is.Number] = is
			paramObjByName[is.Name] = is

			// store id -> name for trace
			tm.AddName(is.Number, is.Name, "interface")

			rtr := RouterDevByName[rtrDesc.Name]
			rtr.addIntrfc(is)
		}
	}

	for _, endptDesc := range topoCfg.Endpts {
		for _, intrfc := range endptDesc.Interfaces {
			// create a runtime representation from its desc representation
			is := createIntrfcStruct(&intrfc)

			// store id -> name for trace
			tm.AddName(is.Number, intrfc.Name, "interface")

			// for paramObj interface
			paramObjByID[is.Number] = is
			paramObjByName[is.Name] = is

			// look up endpting endpt, use not from endpt's desc representation
			endpt := EndptDevByName[endptDesc.Name]
			endpt.addIntrfc(is)
		}
	}

	for _, switchDesc := range topoCfg.Switches {
		for _, intrfc := range switchDesc.Interfaces {
			// create a runtime representation from its desc representation
			is := createIntrfcStruct(&intrfc)

			// store id -> name for trace
			tm.AddName(is.Number, is.Name, "interface")

			// for paramObj interface
			paramObjByID[is.Number] = is
			paramObjByName[intrfc.Name] = is

			// look up endpting switch, using switch name from desc
			// representation
			swtch := SwitchDevByName[switchDesc.Name]
			swtch.addIntrfc(is)
		}
	}

	// fetch the flow descriptions
	for _, flowDesc := range topoCfg.Flows {
		// create a runtime representation from its desc representation
		bgf := createBgfStruct(&flowDesc)

		// nil returned if parameters don't support a flow (like zero rate)
		if bgf == nil {
			continue
		}

		// save pointer to net accessible by id or name
		FlowByID[bgf.FlowID] = bgf
		FlowByName[bgf.Name] = bgf

		// for paramObj interface
		paramObjByID[bgf.Number] = bgf
		paramObjByName[bgf.Name] = bgf

		// store id -> name for trace
		tm.AddName(bgf.Number, bgf.Name, "flow")
	}

	// link the connect fields, now that all interfaces are known
	// loop over routers
	for _, rtrDesc := range topoCfg.Routers {
		// loop over interfaces the router endpts
		for _, intrfc := range rtrDesc.Interfaces {
			// link the run-time representation of this interface to the
			// run-time representation of the interface it connects, if any
			// set the run-time pointer to the network faced by the interface
			linkIntrfcStruct(&intrfc)
		}
	}

	// loop over endpts
	for _, endptDesc := range topoCfg.Endpts {
		// loop over interfaces the endpt endpts
		for _, intrfc := range endptDesc.Interfaces {
			// link the run-time representation of this interface to the
			// run-time representation of the interface it connects, if any
			// set the run-time pointer to the network faced by the interface
			linkIntrfcStruct(&intrfc)
		}
	}

	// loop over switches
	for _, switchDesc := range topoCfg.Switches {
		// loop over interfaces the switch endpts
		for _, intrfc := range switchDesc.Interfaces {
			// link the run-time representation of this interface to the
			// run-time representation of the interface it connects, if any
			// set the run-time pointer to the network faced by the interface
			linkIntrfcStruct(&intrfc)
		}
	}

	for _, eptDev := range EndptDevByID {
		eptDev.HashID = hashID(eptDev)
	}
		
	for _, rtrDev := range RouterDevByID {
		rtrDev.HashID = hashID(rtrDev)
	}
	for _, swtchDev := range SwitchDevByID {
		swtchDev.HashID = hashID(swtchDev)
	}
		

	// networks have slices with pointers with things that
	// we know now are initialized, so can finish the initialization

	// loop over networks
	for _, netd := range topoCfg.Networks {
		// find the run-time representation of the network
		net := NetworkByName[netd.Name]

		// initialize it from the desc description of the network
		net.initNetworkStruct(&netd)
	}

    sortedIDs := []int{}
    for _, dev := range TopoDevByID {
        sortedIDs = append(sortedIDs, dev.DevID())
    }
    sort.Ints(sortedIDs)

	// initialize the starting point for new nodes
	// to be one larger than the maximum ID seen among devices	
	initNewNodeID( sortedIDs[len(sortedIDs)-1] + 1 )

	for didx := 0; didx < len(sortedIDs); didx += 1 {
		devID := sortedIDs[didx]
        dev := TopoDevByID[devID]

        // create directed nodes
        egressNode := intPair{i:devID, j:0}

        // obtain ids and remember them as mapped to by devID
        egressNodeID := newNodeID() 
		
        directedNodeType[egressNodeID] = fmt.Sprintf("device %s source", dev.DevName())

        directedNodes[egressNodeID] = egressNode
        directedTopoGraph[egressNodeID] = make([]int,0)
		//fmt.Printf("%d : DTG egress dev %s\n", egressNodeID, dev.DevName())

        ingressNodeID := newNodeID()

        ingressNode   := intPair{i:devID, j:1}
        directedNodeType[ingressNodeID] = fmt.Sprintf("device %s destination", dev.DevName())

        directedNodes[ingressNodeID] = ingressNode
        directedTopoGraph[ingressNodeID] = make([]int,0)
		//fmt.Printf("%d : DTG ingress dev %s\n", ingressNodeID, dev.DevName())

        devIDToDirectedID[devID] = []int{egressNodeID, ingressNodeID}

        directedIDToDevID[egressNodeID] = devID
        directedIDToDevID[ingressNodeID] = devID

        // if the device is not an endpoint put an edge from the destination node to the source node
        if dev.DevType() != EndptCode {
            directedTopoGraph[ingressNodeID] = []int{egressNodeID}
			//fmt.Printf("dev %s, %d -> %d\n", dev.DevName(), ingressNodeID, egressNodeID)
        } 

        // find the interfaces on devID, create a node for each 
        for _,intrfc := range dev.DevIntrfcs() {
			// create and add the ingress and egress directed intrfc nodes related to intrfc
			// all the on-dev linkage needed is done, need later to connected directed nodes 
			// representing interfaces on different devices
			addDirectedIntrfcs(dev.DevID(), intrfc)
		}
	}

	connGraph = buildconnGraph(directedTopoGraph)

	// add the connections expressed in the Direct and Networked slices, these were inserted
	// by calls to linkIntrfc
	for dev1ID, dev1 := range TopoDevByID {
		for _, dev1Intrfc := range dev1.DevIntrfcs() {
			netID := dev1Intrfc.Faces.Number
			for _, dev2Intrfc := range dev1Intrfc.Direct {
				dev2ID := dev2Intrfc.Device.DevID()
				AddConnection( dev1ID, dev2ID, netID, dev1Intrfc.Mode)
			}
		
			for _, dev2Intrfc := range dev1Intrfc.Networked {
				dev2ID := dev2Intrfc.Device.DevID()
				AddConnection( dev1ID, dev2ID, netID, dev1Intrfc.Mode)
			}
		}
	}	

	// put all the connections recorded in the Direct and Networked fields into the topoGraph
    for didx := 0; didx < len(sortedIDs); didx += 1 {
		devID := sortedIDs[didx]
        dev := TopoDevByID[devID]

		for _, intrfc := range dev.DevIntrfcs()	{
			devID := intrfc.Device.DevID()
			netID := intrfc.Faces.Number
			if len(intrfc.Direct) > 0 { 
				for _, nbrIntrfc := range intrfc.Direct {
					nbrID := nbrIntrfc.Device.DevID()	
					connectIDs(topoGraph, devID, nbrID, intrfc.Number, nbrIntrfc.Number)
					connectIntrfcs(directedTopoGraph,   intrfc.Number, nbrIntrfc.Number)
					AddConnection(devID, nbrID,	netID, DirectedMode)
				}
			}

			if len(intrfc.Networked) > 0 { 
				for _, nbrIntrfc := range intrfc.Networked {
					nbrID := nbrIntrfc.Device.DevID()	
					connectIDs(topoGraph, devID, nbrID, intrfc.Number, nbrIntrfc.Number)
					connectIntrfcs(directedTopoGraph,   intrfc.Number, nbrIntrfc.Number)
					AddConnection(devID, nbrID,	netID, NetworkedMode)
				}
			}
		}
	}
}

func rmEdgeIntrfcHome(homeIntrfc, nbrIntrfc *intrfcStruct, itype IntrfcType) bool {
	homeDev := homeIntrfc.Device
	nbrDev  := nbrIntrfc.Device

	homeID  := homeDev.DevID()
	nbrID   := nbrDev.DevID()

	// remove edge from TopoGraph
	idx := slices.Index(topoGraph[homeID], nbrID)
	if idx > -1  {
		topoGraph[homeID] = append(topoGraph[homeID][:idx], topoGraph[homeID][idx+1:]...)
	} else {
		return false
	}

	var found bool
	var success bool

	for _, intrfc := range homeDev.DevIntrfcs() {
		switch itype {
			case DirectedMode :
				peer := intrfc.Direct[0].Device
				peerID := peer.DevID()
				if (len(intrfc.Direct) > 0) && (peerID == nbrID) {
					// found it
					success = rmConnection(DirectedMode, intrfc, intrfc.Direct[0])
					if success {
						return false
					}
					found = true
					break
				}

			case NetworkedMode:
				for _, nbrIntrfc := range intrfc.Networked {
					if nbrIntrfc.Device.DevID() == nbrID {
						success = rmConnection(NetworkedMode, intrfc, nbrIntrfc)
						if success {
							return false
						}
						found = true
						break
					}
				}
		}

		if found {
			break
		}
	}
	return true
}


func createBgfStruct(fd *FlowDesc) *Flow {
	bfg := CreateFlow(fd.Name, fd.SrcDev, fd.DstDev, fd.ReqRate, fd.FrameSize, fd.Mode, 0, fd.Groups)
	return bfg
}

// addTopoDevLookup puts a new entry in the TopoDevByID and TopoDevByName
// maps if that entry does not already exist
func addTopoDevLookup(tdID int, tdName string, td TopoDev) {
	_, present1 := TopoDevByID[tdID]
	if present1 {
		msg := fmt.Sprintf("index %d over-used in TopoDevByID\n", tdID)
		panic(msg)
	}
	_, present2 := TopoDevByName[tdName]
	if present2 {
		msg := fmt.Sprintf("name %s over-used in TopoDevByName\n", tdName)
		panic(msg)
	}

	TopoDevByID[tdID] = td
	TopoDevByName[tdName] = td
}

// Initialize the data structures for the background computation component
// of the given endpoint
func InitializeBckgrndEndpt(evtMgr *evtm.EventManager, endptDev *EndPtDev) {
	if !(endptDev.EndptState.BckgrndRate > 0.0) {
		return
	}

	ts := endptDev.EndptSched

	// only do this once
	if ts.bckgrndOn {
		return
	}

	rho := endptDev.EndptState.BckgrndRate * endptDev.EndptState.BckgrndSrv

	// compute the initial number of busy cores
	busy := int(math.Round(float64(ts.cores) * rho))

	// schedule the background task arrival process
	u01 := u01List[endptDev.EndptState.BckgrndIdx]
	endptDev.EndptState.BckgrndIdx = (endptDev.EndptState.BckgrndIdx + 1) % numU01

	arrival := -math.Log(1.0-u01) / endptDev.EndptState.BckgrndRate
	evtMgr.Schedule(endptDev, nil, addBckgrnd, vrtime.SecondsToTime(arrival))

	// set some cores busy
	for idx := 0; idx < busy; idx++ {
		ts.inBckgrnd += 1
		u01 := u01List[endptDev.EndptState.BckgrndIdx]
		endptDev.EndptState.BckgrndIdx = (endptDev.EndptState.BckgrndIdx + 1) % numU01
		service := -endptDev.EndptState.BckgrndSrv * math.Log(1.0-u01)
		evtMgr.Schedule(endptDev, nil, rmBckgrnd, vrtime.SecondsToTime(service))
	}
	ts.bckgrndOn = true
}

// InitializeBckgrnd initializes the background computation component of
// all the endpoints in the model
func InitializeBckgrnd(evtMgr *evtm.EventManager) {
	for _, endptDev := range EndptDevByName {
		InitializeBckgrndEndpt(evtMgr, endptDev)
	}
}

type argType int
const (
	floatType argType = iota
	intType 
	boolType
	strType
)

func UnwrapInt(wrapped string) int {
	if !strings.Contains(wrapped, "INT") {
		panic("UnwrapInt asked to unwrapping non-INT string")
	}
	modified := strings.Replace(wrapped,"INT","",1)
	modified = strings.ReplaceAll(modified,"(","")
	modified = strings.ReplaceAll(modified,")","")
	value, err := strconv.Atoi(modified)
	if err != nil {
		fmt.Printf("UnwrapInt asked to unwrap %s\n", wrapped)
		panic(err)
	}
	return value
}

func UnwrapFloat(wrapped string) float64 {
	if !strings.Contains(wrapped, "FLOAT") {
		panic("UnwrapFloat asked to unwrapping non-FLOAT string")
	}

	modified := strings.Replace(wrapped,"FLOAT","",1)
	modified = strings.ReplaceAll(modified,"(","")
	modified = strings.ReplaceAll(modified,")","")
	value, err := strconv.ParseFloat(modified, 64)
	if err != nil {
		fmt.Printf("UnwrapFloat asked to unwrap %s\n", wrapped)
		panic(err)
	}
	return value
}

func UnwrapBool(wrapped string) bool {
	if !strings.Contains(wrapped, "BOOL") {
		panic("UnwrapBool asked to unwrapping non-BOOL string")
	}

	modified := strings.Replace(wrapped,"BOOL","",1)
	modified = strings.ReplaceAll(modified,"(","")
	modified = strings.ReplaceAll(modified,")","")

	// if modfied is "1" or "True", or "true", or "T" return True
	if modified == "1" || modified == "True" || modified == "true" || modified == "T" {
		return true
	}

	if modified == "0" || modified == "False" || modified == "false" || modified == "F" {
		return false
	}
	fmt.Printf("UnwrapBool asked to unwrap %s\n", wrapped)
	panic("bye")
}
	
func UnwrapStr(wrapped string) string {
	if !strings.Contains(wrapped, "STR") {
		panic("UnwrapStr asked to unwrapping non-STR string")
	}

	modified := strings.Replace(wrapped,"STR","",1)
	modified = strings.ReplaceAll(modified,"(","")
	modified = strings.ReplaceAll(modified,")","")
	return modified
}

func Unwrap(wrapped string) (argType, string) {
	if strings.Contains(wrapped, "INT") {
		value := UnwrapInt(wrapped)
		return intType, string(value)
	}

	if strings.Contains(wrapped, "FLOAT") {
		value := UnwrapFloat(wrapped)
		vf := strconv.FormatFloat(value, 'f', -1, 64)
		return floatType, vf
	}

	if strings.Contains(wrapped, "BOOL") {
		value := UnwrapBool(wrapped)
		vb := strconv.FormatBool(value)
		return boolType, vb
	}

	if strings.Contains(wrapped, "STR") {
		value := UnwrapStr(wrapped)
		return strType, value
	}

	fmt.Printf("Unwrap given unwrappable string %s\n", wrapped)
	return strType, ""
}

func SharedNetworks(dev1ID, dev2ID int) ([]int, []int) {
	dev1 := TopoDevByID[dev1ID]
	dev2 := TopoDevByID[dev2ID]

	nets1 := make(map[int]bool)
	nets2 := make(map[int]bool)

	for _, intrfc1 := range dev1.DevIntrfcs() {
		if len(intrfc1.Direct) > 0 {
			nets1[intrfc1.Faces.Number] = true
		} 
		if len(intrfc1.Networked) > 0 {
			nets1[intrfc1.Faces.Number] = true
		}
	}

	for _, intrfc2 := range dev2.DevIntrfcs() {
		if len(intrfc2.Direct) > 0 {
			nets2[intrfc2.Faces.Number] = true
		}
 
		if len(intrfc2.Networked) > 0 {
			nets2[intrfc2.Faces.Number] = true
		}
	}

	shared_nets := make(map[int]bool)
	for net1 := range nets1 {
		_, present := nets2[net1]
		if present {
			shared_nets[net1] = true
		}
	}

	for net2 := range nets2 {
		_, present := nets1[net2]
		if present {
			shared_nets[net2] = true
		}
	}
	shared_rtn := []int{}	
	for net := range shared_nets {
		shared_rtn = append(shared_rtn, net)
	}

	nets1 = make(map[int]bool)
	nets2 = make(map[int]bool)

	for _, net := range dev1.DevNets() {
		nets1[net.Number] = true
	}	
 
	for _, net := range dev2.DevNets() {
		nets2[net.Number] = true
	}	

	potential_nets := make(map[int]bool)
	for net1 := range nets1 {
		_, present := nets2[net1]
		if present {
			potential_nets[net1] = true
		}
	}

	for net2 := range nets2 {
		_, present := nets1[net2]
		if present {
			potential_nets[net2] = true
		}
	}

	potential_rtn := []int{}	
	for net := range potential_nets {
		potential_rtn = append(potential_rtn, net)
	}
	return shared_rtn, potential_rtn
}	
			
