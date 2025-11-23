package mrnes

import (
	"fmt"
	"github.com/iti/evt/evtm"
	"github.com/iti/evt/vrtime"
	"github.com/iti/rngstream"
	"golang.org/x/exp/slices"
    "path/filepath"
	"math"
	"path"
	"sort"
	"strconv"
)

// opTimeDesc holds data describing the time required to perform a device operation,
// depending on the device's interface bandwidths and the length of the packet used
// in the measurement
type opTimeDesc struct {
	execTime, bndwdth float64
	pcktLen           int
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

// devExecTimeTbl holds the execution time descriptions.
// Highest order index is the operation type (e.g., 'route', 'switch')
// Next order index is the model of the device, which points to a list
// of measurements that may vary in packet length and device interface bandwidth
var devExecTimeTbl map[string]map[string][]opTimeDesc

type OpMethod func(TopoDev, string, *NetworkMsg) float64
type FuncMethod func(TopoDev, string, *NetworkMsg, float64) float64

var expEvtMgr *evtm.EventManager

// FeedDescList holds a list of descriptors of all the feeds
var FeedDescList []*FeedDesc
var FeedActive bool
var InputDir string

var id2hash map[int]uint32 = make(map[int]uint32)

// set up an empty method to test against when looking to follow the link to the FuncMethod
func emptyFuncMethod(topo TopoDev, arg string, msg *NetworkMsg, now float64) float64 {
	return 0.0
}

func computeMethod(topo TopoDev, funcName string, msg *NetworkMsg, now float64) float64 {
    serviceTime :=  DelayThruDevice(topo.DevModel(), funcName, msg.MsgLen, false)
    startService := now
    var newEndService float64
    if topo.DevType() == SwitchCode {
        switchDev := topo.(*switchDev)
        if now < switchDev.SwitchState.FuncEndService {
            startService = switchDev.SwitchState.FuncEndService
        }
        // figure delay due to waiting for background flows that arrive ahead of it
        // mean number in system is rho + (0.5)*(rho^2/(1-rho)), which
        // we multiply times the serviceTime
        // look up the sum of flows into the device
        var Lambda float64
        for _, intrfc := range topo.DevIntrfcs() {
            Lambda += intrfc.State.IngressLambda
        }
        rho := math.Min(Lambda*serviceTime,0.99)
        meanInSys := rho + 0.5*(rho*rho/(1.0-rho))
        newEndService = startService+serviceTime*(1.0 + meanInSys)
        switchDev.SwitchState.FuncEndService = newEndService
    } else {
        routerDev := topo.(*routerDev)
        if now < routerDev.RouterState.FuncEndService {
            startService = routerDev.RouterState.FuncEndService
        }
        var Lambda float64
        for _, intrfc := range topo.DevIntrfcs() {
            Lambda += intrfc.State.IngressLambda
        }
        rho := math.Min(Lambda*serviceTime,0.99)
        meanInSys := rho + 0.5*(rho*rho/(1.0-rho))
        newEndService = startService+serviceTime*(1.0 + meanInSys)

        routerDev.RouterState.FuncEndService = newEndService
    }
    return newEndService-now 
}

// first index is type of device model.  Second index is function
// code for which there is a function
var devExecFuncList map[string][]string
var devExecOpList map[string][]string
//var devExecFuncTbl map[string]FuncMethod = map[string]FuncMethod{"compute": computeMethod}
var devExecFuncTbl map[string]FuncMethod = map[string]FuncMethod{"compute": computeMethod}
var devExecOpTbl map[string]OpMethod = make(map[string]OpMethod)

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
func buildDevExecTimeTbl(detl *DevExecList) map[string]map[string][]opTimeDesc {
	det := make(map[string]map[string][]opTimeDesc)

	// the device timings are organized in the desc structure as a map indexed by operation type
	// (e.g., "switch", "route")
	for opType, mapList := range detl.Times {

		// initialize the value for map[opType] if needed
		_, present := det[opType]
		if !present {
			det[opType] = make(map[string][]opTimeDesc)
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
				det[opType][model] = []opTimeDesc{}
			}

			det[opType][model] = append(det[opType][model],
				opTimeDesc{execTime: devExecDesc.ExecTime, pcktLen: devExecDesc.PcktLen, bndwdth: bndwdth})
		}

		// make sure that list is sorted by packet length
		for model := range det[opType] {
			sort.Slice(det[opType][model], func(i, j int) bool { return det[opType][model][i].pcktLen < det[opType][model][j].pcktLen })
		}
	}

	// add default's for "switch" and "route"
	_, present := det["switch"]
	if !present {
		det["switch"] = make(map[string][]opTimeDesc)
	}
	_, present = det["switch"]["default"]
	if !present {
		det["switch"]["default"] = []opTimeDesc{}
	}
	if len(det["switch"]["default"]) == 0 {
		det["switch"]["default"] = append(det["switch"]["default"], opTimeDesc{execTime: 20e-6, pcktLen: 0, bndwdth: defaultIntrfcBndwdth})
	}

	_, present = det["route"]
	if !present {
		det["route"] = make(map[string][]opTimeDesc)
	}
	_, present = det["route"]["default"]
	if !present {
		det["route"]["default"] = []opTimeDesc{}
	}
	if len(det["route"]["default"]) == 0 {
		det["route"]["default"] = append(det["route"]["default"], opTimeDesc{execTime: 100e-6, pcktLen: 0, bndwdth: defaultIntrfcBndwdth})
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

// LoadDevExec reads in the device-oriented function timings, puts
// them in a global table devExecTimeTbl
func LoadDevExec(devExecFile string) error {
	empty := make([]byte, 0)
	ext := path.Ext(devExecFile)
	useYAML := (ext == ".yaml") || (ext == ".yml")
	del, err := ReadDevExecList(devExecFile, useYAML, empty)
	if err != nil {
		return err
	}
	devExecTimeTbl = buildDevExecTimeTbl(del)

    // gather references to device functions
    devExecFuncList = make(map[string][]string)
    devExecOpList = make(map[string][]string)

	for _, mapList := range del.Times {
        for _, entry := range mapList {
            // skip the operation descriptions, leaving the devfunc
            devmodel := entry.Model
            if len(entry.DevFunc) > 0 {
                devfunc := entry.DevFunc
                _, present := devExecFuncList[devmodel]
                if !present {
                    devExecFuncList[devmodel] = []string{}
                }
                devExecFuncList[devmodel] = append(devExecFuncList[devmodel], devfunc)
            } else { 
                devop := entry.DevOp
                _, present := devExecOpList[devmodel]
                if !present {
                    devExecOpList[devmodel] = []string{}
                }
                devExecOpList[devmodel] = append(devExecOpList[devmodel], devop)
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
	ipFile   := dictFiles["ipmap"]

	InitFlowList()

	// load device execution times first so that initialization of
	// topo interfaces get access to device timings
	err1 := LoadDevExec(devExecFile)
	err2 := LoadTopo(topoFile, idCounter, traceMgr)
	err3 := LoadStateParams(baseFile)
	
	bckgrndRNG := rngstream.New("bckgrnd")
	u01List = make([]float64, numU01)
	for idx := 0; idx < numU01; idx++ {
		u01List[idx] = bckgrndRNG.RandU01()
	}

	// StartFlows will create global network portal ActivePortal needed by LoadIPMap
	StartFlows(evtMgr)

	err4 := LoadIPMap(ipFile)
	errs := []error{err1, err2, err3, err4}

    // StartFeeds will schedule the feed routines
    StartFeeds(evtMgr) 

	// note that nil is returned if all errors are nil
	return ReportErrs(errs)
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

var RouterDevByID map[int]*routerDev
var RouterDevByName map[string]*routerDev

var EndptDevByID map[int]*endptDev
var EndptDevByName map[string]*endptDev

var SwitchDevByID map[int]*switchDev
var SwitchDevByName map[string]*switchDev

var FlowByID map[int]*Flow
var FlowByName map[string]*Flow

var NetworkByID map[int]*networkStruct
var NetworkByName map[string]*networkStruct

var IntrfcByID map[int]*intrfcStruct
var IntrfcByName map[string]*intrfcStruct

var TopoDevByID map[int]TopoDev
var TopoDevByName map[string]TopoDev

var topoGraph map[int][]int

// indices of directedTopoGraph are ids derived from position in directedNodes slide
var directedTopoGraph map[int][]int

// index of the directed node is its identity.  The 'i' component of the intPair is its devID, j is 0 if the source, 1 if dest
var directedNodes []intPair
var directedNodeType map[int]string

// index is devID, i compoment of intPair is directed id of source, j is directed id of destination
// var devIDToDirectedID map[int]intPair
var devIDToDirectedID map[int][]int

var directedIDToDevID map[int]int
var ingressIntrfcIDToDirectedID map[int]int
var egressIntrfcIDToDirectedID map[int]int
var directedNodeIntrfcs map[int][]int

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

func connectDirectedIDs(dtg map[int][]int, dev1IntrfcID, dev2IntrfcID int) {

    // point the dev1IntrfcID interface node to the dev2IntrfcID node
    directedDev1IntrfcID, present1 := egressIntrfcIDToDirectedID[dev1IntrfcID]
    if !present1 {
        panic(fmt.Errorf("failure to find directID for egress interface"))
    }

    directedDev2IntrfcID, present2 := ingressIntrfcIDToDirectedID[dev2IntrfcID]
    if !present2 {
        panic(fmt.Errorf("failure to find directID for ingress interface"))
    }

    _, present3 := dtg[directedDev1IntrfcID]
    if !present3 {
        dtg[directedDev1IntrfcID] = make([]int,0)
    }
    dtg[directedDev1IntrfcID] = append(dtg[directedDev1IntrfcID], directedDev2IntrfcID)

	id2hash[directedDev1IntrfcID] = IntrfcByID[dev1IntrfcID].HashID
	id2hash[directedDev2IntrfcID] = IntrfcByID[dev2IntrfcID].HashID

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
	if !slices.Contains(tg[id1], id2) {
		tg[id1] = append(tg[id1], id2)
	}

	// add id1 to id2's list of peers, if not already present
	if !slices.Contains(tg[id2], id1) {
		tg[id2] = append(tg[id2], id1)
	}
	routeStepIntrfcs[intPair{i: id1, j: id2}] = intPair{i: intrfc1, j: intrfc2}

	id2hash[id1] = TopoDevByID[id1].DevHashID()
	id2hash[id2] = TopoDevByID[id2].DevHashID()
}

// createTopoReferences reads from the input TopoCfg file to create references
func createTopoReferences(topoCfg *TopoCfg, tm *TraceManager) {
	// initialize the maps and slices used for object lookup
	TopoDevByID = make(map[int]TopoDev)
	TopoDevByName = make(map[string]TopoDev)

	paramObjByID = make(map[int]paramObj)
	paramObjByName = make(map[string]paramObj)

	EndptDevByID = make(map[int]*endptDev)
	EndptDevByName = make(map[string]*endptDev)

	SwitchDevByID = make(map[int]*switchDev)
	SwitchDevByName = make(map[string]*switchDev)

	RouterDevByID = make(map[int]*routerDev)
	RouterDevByName = make(map[string]*routerDev)

	NetworkByID = make(map[int]*networkStruct)
	NetworkByName = make(map[string]*networkStruct)

	FlowByID = make(map[int]*Flow)
	FlowByName = make(map[string]*Flow)

	IntrfcByID = make(map[int]*intrfcStruct)
	IntrfcByName = make(map[string]*intrfcStruct)

	topoGraph = make(map[int][]int)
    directedTopoGraph = make(map[int][]int)
    directedNodes = make([]intPair,0)
    directedNodeType = make(map[int]string)
    devIDToDirectedID = make(map[int][]int)
    directedIDToDevID = make(map[int]int)
    ingressIntrfcIDToDirectedID = make(map[int]int)
    egressIntrfcIDToDirectedID = make(map[int]int)

    directedNodeIntrfcs = make(map[int][]int)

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
	}

	// include lists of interfaces for each device
	for _, rtrDesc := range topoCfg.Routers {
		for _, intrfc := range rtrDesc.Interfaces {

			// create a runtime representation from its desc representation
			is := createIntrfcStruct(&intrfc)

			// save is for reference by id or name
			IntrfcByID[is.Number] = is
			IntrfcByName[intrfc.Name] = is

			// for paramObj interface
			paramObjByID[is.Number] = is
			paramObjByName[intrfc.Name] = is

			// store id -> name for trace
			tm.AddName(is.Number, intrfc.Name, "interface")

			rtr := RouterDevByName[rtrDesc.Name]
			rtr.addIntrfc(is)
		}
	}

	for _, endptDesc := range topoCfg.Endpts {
		for _, intrfc := range endptDesc.Interfaces {
			// create a runtime representation from its desc representation
			is := createIntrfcStruct(&intrfc)

			// save is for reference by id or name
			IntrfcByID[is.Number] = is
			IntrfcByName[intrfc.Name] = is

			// store id -> name for trace
			tm.AddName(is.Number, intrfc.Name, "interface")

			// for paramObj interface
			paramObjByID[is.Number] = is
			paramObjByName[intrfc.Name] = is

			// look up endpting endpt, use not from endpt's desc representation
			endpt := EndptDevByName[endptDesc.Name]
			endpt.addIntrfc(is)
		}
	}

	for _, switchDesc := range topoCfg.Switches {
		for _, intrfc := range switchDesc.Interfaces {
			// create a runtime representation from its desc representation
			is := createIntrfcStruct(&intrfc)

			// save is for reference by id or name
			IntrfcByID[is.Number] = is
			IntrfcByName[intrfc.Name] = is

			// store id -> name for trace
			tm.AddName(is.Number, intrfc.Name, "interface")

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

	for didx := 0; didx < len(sortedIDs); didx += 1 {
		devID := sortedIDs[didx]
        dev := TopoDevByID[devID]

        // create directed nodes
        srcNode := intPair{i:devID, j:0}

        // obtain ids and remember them as mapped to by devID
        srcNodeID := len(directedNodes)
        directedNodeType[srcNodeID] = fmt.Sprintf("device %s source", dev.DevName())

        directedNodes = append(directedNodes, srcNode)
        directedTopoGraph[srcNodeID] = make([]int,0)    // list of directed edges from this source to other nodes

        dstNodeID := len(directedNodes)
        dstNode   := intPair{i:devID, j:1}
        directedNodeType[dstNodeID] = fmt.Sprintf("device %s destination", dev.DevName())

        directedNodes = append(directedNodes, dstNode)
        directedTopoGraph[dstNodeID] = make([]int,0)
        devIDToDirectedID[devID] = []int{srcNodeID, dstNodeID}

        directedIDToDevID[srcNodeID] = devID
        directedIDToDevID[dstNodeID] = devID

        // if the device is not an endpoint put an edge from the destination node to the source node
        if dev.DevType() != EndptCode {
            directedTopoGraph[dstNodeID] = []int{srcNodeID}
        } 

        // find the interfaces on devID, create a node for each 
        for _,intrfc := range dev.DevIntrfcs() {

            ingressIntrfcNodeID := len(directedNodes)
            // have the interface node hold the directed ID of the destination.
            // j coordinate is 2 to indicate an ingress interface node
            ingressIntrfcNode := intPair{i:dstNodeID, j:2}
            directedNodeType[ingressIntrfcNodeID] = fmt.Sprintf("device %s ingress intrfc", dev.DevName())

            directedNodes = append(directedNodes, ingressIntrfcNode)
            directedTopoGraph[ingressIntrfcNodeID] = []int{dstNodeID}  // intrfcNode points to destination endpoint node

            _, present := directedNodeIntrfcs[dstNodeID]
            if !present {
                directedNodeIntrfcs[dstNodeID] = make([]int,0)
            }
            directedNodeIntrfcs[dstNodeID] = append(directedNodeIntrfcs[dstNodeID], ingressIntrfcNodeID) 
    
            egressIntrfcNodeID := len(directedNodes)
            // have the interface node hold the directed ID of the destination.
            // j coordinate is 3 to indicate an ingress interface node
            egressIntrfcNode := intPair{i:srcNodeID, j:3}
            directedNodeType[egressIntrfcNodeID] = fmt.Sprintf("device %s egress intrfc", dev.DevName())

            directedNodes = append(directedNodes, egressIntrfcNode)

            _, present = directedNodeIntrfcs[srcNodeID]
            if !present {
                directedNodeIntrfcs[srcNodeID] = make([]int,0)
            }
            directedNodeIntrfcs[srcNodeID] = append(directedNodeIntrfcs[srcNodeID], egressIntrfcNodeID) 
    
            directedTopoGraph[srcNodeID] = append(directedTopoGraph[srcNodeID], egressIntrfcNodeID)

            directedIDToDevID[ingressIntrfcNodeID] = intrfc.Number
            directedIDToDevID[egressIntrfcNodeID] = intrfc.Number

            ingressIntrfcIDToDirectedID[intrfc.Number] = ingressIntrfcNodeID 
            egressIntrfcIDToDirectedID[intrfc.Number]  = egressIntrfcNodeID 
        }
    }

	// put all the connections recorded in the Cabled and Wireless fields into the topoGraph
    for didx := 0; didx < len(sortedIDs); didx += 1 {
		devID := sortedIDs[didx]
        dev := TopoDevByID[devID]

		for _, intrfc := range dev.DevIntrfcs() {
			connected := false
			if intrfc.Cable != nil && compatibleIntrfcs(intrfc, intrfc.Cable) {
				peerID := intrfc.Cable.Device.DevID()
				connectIDs(topoGraph, devID, peerID, intrfc.Number, intrfc.Cable.Number)
                connectDirectedIDs(directedTopoGraph, intrfc.Number, intrfc.Cable.Number)
				connected = true
			}

			if !connected && len(intrfc.Carry) > 0 {
				for _, cintrfc := range intrfc.Carry {
					if compatibleIntrfcs(intrfc, cintrfc) {
						peerID := cintrfc.Device.DevID()
						connectIDs(topoGraph, devID, peerID, intrfc.Number, cintrfc.Number)
                        connectDirectedIDs(directedTopoGraph, intrfc.Number, cintrfc.Number)
						connected = true
					}
				}
			}

			if !connected && len(intrfc.Wireless) > 0 {
				for _, conn := range intrfc.Wireless {
					peerID := conn.Device.DevID()
					connectIDs(topoGraph, devID, peerID, intrfc.Number, conn.Number)
                    connectDirectedIDs(directedTopoGraph, intrfc.Number, conn.Number)
				}
			}
		}
	 }
}

func createBgfStruct(fd *FlowDesc) *Flow {
	bfg := CreateFlow(fd.Name, fd.SrcDev, fd.DstDev, fd.ReqRate, fd.FrameSize, fd.Mode, 0, fd.Groups)
	return bfg
}

// compatibleIntrfcs checks whether the named pair of interfaces are compatible
// w.r.t. their state on cable, carry, and wireless
func compatibleIntrfcs(intrfc1, intrfc2 *intrfcStruct) bool {
	if intrfc1.Cable != nil && intrfc2.Cable != nil {
		return true
	}
	return len(intrfc1.Carry) > 0 && len(intrfc2.Carry) > 0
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
func InitializeBckgrndEndpt(evtMgr *evtm.EventManager, endptDev *endptDev) {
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

