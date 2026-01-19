package mrnes

// routes.go provides functions to create and access shortest path routes through a MrNesbit network

import (
	"fmt"
    "os"
	"container/heap"
	"encoding/json"
	"sort"
	"gopkg.in/yaml.v3"
	"regexp"
	"strings"
	"net"
)

// The general approach we use is to convert a MrNesBits representation of the network
// into the data structures used by a shortest path algorithm we provide.
// Weighting each edge by 1, a shortest path minimizes the number of hops, which is sort of what
// local routing like OSPF does.
//   The network representation from MrNesbits represents devices (Endpt, Switch, Router), with
// a link from devA to devB being represented if there is a direct wired or wireless connection
// between them.  After a path is computed from device to device to device ... we discover the identity
// of the interface through which the path accesses the device, and report that as part of the path.
//
//   The Dijsktra algorithm we call is bidirectional, searching forward from the source node
// and backwards from the destination node until they meet.  The shortest path is computed 
// and cached, indexed by the pair of source/destination node ids.


// The primary index for caching a path is an rtSrc, where the srcIntrfc flag is included for reference
type rtSrc struct {
    srcID int
    srcIntrfc bool
}

// getSP returns the shortest path from the source to destination, using
// bidirectional Dijsktra's algorithm
func getSP(srcID, dstID int, intrfc bool, GP []Graph) []int {

	// use bidirectional Dijkstra's algorithm, search in the forward direction from the source
	// and in the backward direction from the destination
	best, meet, parentF, parentB := BiDijkstra(GP[0], GP[1], srcID, dstID)

	// make sure we found a path
	if best == inf() || meet == -1 {
		fmt.Printf("route from %d to %d is unreachable\n", srcID, dstID)
		return []int{}
	}

	// reconstruct the path from the two directions
	path := buildPath(parentF, parentB, srcID, dstID, meet)

    if path == nil {
		fmt.Printf("route from %d to %d is unreachable\n", srcID, dstID)
        return []int{}
    }

	// the path returned is a sequence of node ids of graph nodes the shortest path follows
	return path
}

// convertNodeSeq extracts the MrNesbits network device ids from a sequence of graph nodes
// (e.g. like a path) and returns that list.  Used to turn a path from a directed graph that
// may have nodes representing interfaces into a sequence of nodes in the undirected graph
// (meaning that every node refers to a device)
func convertNodeSeq(nsQ []int) []int {
	rtn := []int{}
    var prevNodeID int = -1
	for _, nodeID := range nsQ {

        // skip when adjacent nodes are pointing to the same device
        if prevNodeID > -1 && directedIDToDevID[prevNodeID] == directedIDToDevID[nodeID] {
            prevNodeID = nodeID
            continue
        }

        // if the node is an interface skip over it 
        if directedNodes[nodeID].j == 2 || directedNodes[nodeID].j == 3 {
            prevNodeID = nodeID
            continue
        }

		rtn = append(rtn, directedIDToDevID[nodeID])
        prevNodeID = nodeID
	}
	return rtn
}

// connGraphBuilt is a flag which is initialized to false but is set true
// once the connection graph is constructed.
var connGraphBuilt bool

// connGraph is the path/graph representation of the mrnes network graph.
// There are two representations, a forward one and and a backward one, to support
// the bidirectional approach to shortest path discovery
var connGraph []Graph

// routeFrom returns the shortest path (as a sequence of network device identifiers)
// from the named source to the named destination, through the provided graph (in mrnes
// format of device ids).  toIntrfc is true when we are routing to a specific interface
// as we will when routing to an IP address, in which case dstID is an interface ID
func routeFrom(srcID int, edges map[int][]int, dstID int, srcIntrfc, dstIntrfc bool) []int {

	// make sure we've built the path/graph respresentation
	if !connGraphBuilt {
		// buildconnGraph creates the graph, and sets the connGraphBuilt flag
		connGraph = buildconnGraph(edges)
	}

	// nodeSeq holds the desired path expressed as a sequence of path/graph nodes
	nodeSeq := getSP(srcID, dstID, srcIntrfc, connGraph)

    // If the source is a specified interface, then the first element in the nodeSeq
    // sequence should be replaced by the directed source node that contains it 
    if srcIntrfc {
        directedIntrfcID := nodeSeq[0]
        directedSrcID := directedNodes[directedIntrfcID].i
        nodeSeq[0] = directedSrcID
    } 

    // if the destination is not a specified interface, then the
    // next-to-last element in nodeSeq is reference to an interface node and should be removed
    if dstIntrfc {
        // the last node in the sequence is an interface node that should be replaced
        // by a node representing the destination node the interface is attached to    
        lastIdx := len(nodeSeq)-1  
        directedIntrfcID := nodeSeq[lastIdx]
        directedDstID := directedNodes[directedIntrfcID].i
        nodeSeq[lastIdx] = directedDstID
        nodeSeq = nodeSeq[:lastIdx+1]
    }

	// convert the sequence of graph/path nodes to a sequence of MrNesbits device ids
	return convertNodeSeq(nodeSeq)
}

// rtEndpts holds the IDs of the starting and ending points of a route
type rtEndpts struct {
	srcID, dstID int
    srcIntrfc, dstIntrfc bool
}

// commonNetID checks that intrfcA and intrfcB point at the same network and returns its name
func commonNetID(intrfcA, intrfcB *intrfcStruct) int {
	if intrfcA.Faces == nil || intrfcB.Faces == nil {
		panic("interface on route fails to face any network")
	}

	if intrfcA.Faces.Name != intrfcB.Faces.Name {
		panic("interfaces on route do not face the same network")
	}
	return intrfcA.Faces.Number
}

// intrfcsBetween computes identify of the interfaces between routeSteps rsA and rsB
func intrfcsBetween(rsA, rsB int) (int, int) {
	return getRouteStepIntrfcs(rsA, rsB)
}

// pcktRtCache is a cache holding routes that have been discovered, so that
// they do not need to be rediscovered
var pcktRtCache map[rtEndpts]*[]intrfcsToDev = make(map[rtEndpts]*[]intrfcsToDev)

// for each edge in some route keep track of the cached routes that use that edge.
// Used to cancel edges when the underlaying topology changes
var RoutesOnEdge map[intPair][]rtEndpts = make(map[intPair][]rtEndpts)

// findRoute analyzes the topology to discover a least-cost sequence
// of interfaces through which to pass in order to pass from the source device
// whose ID is given to the destination device.  intrfc is true when
// we are routing to a specific interface as we will when routing to an IP address, in which case
// dstID is the identity of the interface
func findRoute(srcID, dstID int, srcIntrfc, dstIntrfc bool) *[]intrfcsToDev {
	endpoints := rtEndpts{srcID: srcID, dstID: dstID, srcIntrfc:srcIntrfc, dstIntrfc:dstIntrfc}

	// if we found and cached it already, return the cached route
	rt, found := pcktRtCache[endpoints]
	if found {
		return rt
	}

    var directedDstID int
    var directedSrcID int

    if dstIntrfc {
		// remember that dstID is the identity of an interface in TopoGraph
        directedDstID, found = ingressIntrfcIDByIntrfcID[dstID]
        if !found {
            panic(fmt.Errorf("interface ID %d not found to have a directed node representation", dstID))
        }
    } else {
        directedDstID = devIDToDirectedID[dstID][1]
    }

    if srcIntrfc {
		// remember that srcID is the identity of an interface in TopoGraph
        directedSrcID, found = egressIntrfcIDByIntrfcID[srcID]
        if !found {
            panic(fmt.Errorf("interface ID %d not found to have a directed node representation", srcID))
        }
    } else {
        directedSrcID = devIDToDirectedID[srcID][0]
    }

	// routeFrom will return a sequence of device IDs, which
	// need to expanded to carry all of the information about a routing
	// step that is expected when traversing a route.  Use the directed graph
    // representation to avoid having endpts be transit devices in routes
	route := routeFrom(directedSrcID, directedTopoGraph, directedDstID, srcIntrfc, dstIntrfc)

	// struct intrfcsToDev describes a step in the route
	routePlan := make([]intrfcsToDev, 0)

	// touch each device named in the route discovered from the graph analysis
	for idx := 1; idx < len(route); idx++ {

		// what's the ID of the device at this step of the route?
		devID := route[idx]

		// what are the identities of the interface out of which the route passes
		// from the previous device and the interface into which the route passes to reach devID
		srcIntrfcID, dstIntrfcID := intrfcsBetween(route[idx-1], devID)

		networkID := IntrfcByID[ dstIntrfcID ].Faces.Number

		istp := intrfcsToDev{srcIntrfcID: srcIntrfcID, dstIntrfcID: dstIntrfcID, 
			netID: networkID, devID: devID}
		routePlan = append(routePlan, istp)

		// remember the key used to cache this route
		edgeIntrfcs := intPair{i:srcIntrfcID, j:dstIntrfcID}
		_, present := RoutesOnEdge[edgeIntrfcs]
		if !present {
			RoutesOnEdge[edgeIntrfcs] = make([]rtEndpts,0)
		}
		RoutesOnEdge[edgeIntrfcs] = append(RoutesOnEdge[edgeIntrfcs], endpoints)
	}
	pcktRtCache[endpoints] = &routePlan
	return &routePlan
}

func cancelRoutesOnEdge(srcIntrfcID, dstIntrfcID int) {
	edgeIntrfcs := intPair{i:srcIntrfcID, j:dstIntrfcID}
	routes, present := RoutesOnEdge[edgeIntrfcs]
	if present {
		for _, endpt := range routes {
			delete(pcktRtCache, endpt)
		}
	}

	edgeIntrfcs = intPair{i:dstIntrfcID, j:srcIntrfcID}
	routes, present = RoutesOnEdge[edgeIntrfcs]
	if present {
		for _, endpt := range routes {
			delete(pcktRtCache, endpt)
		}
	}
}

type Edge struct {
	to     int
	weight int64
	Active bool		// allow for being disabled, in the future, currently always true
}

// there will be two graphs, each a mapping from node id to list of nodes it reaches
//type Graph [][]Edge
type Graph map[int][]Edge


// Prioirty queue stuff
type Item struct {
	node int
	dist int64
}

type PriorityQueue []Item

func (pq PriorityQueue) Len() int           { return len(pq) }

// the tie-breaker on Less assures determinism in selection of min-cost route when there are
// multiple choices possible. The id2hash dictionary gives access to unique ids for the graph nodes
// that will not change in multiple runs with the same topology.
func (pq PriorityQueue) Less(i, j int) bool { 
	return pq[i].dist < pq[j].dist || (pq[i].dist == pq[j].dist && id2hash[pq[i].node] < id2hash[pq[j].node])
} 
 
func (pq PriorityQueue) Swap(i, j int)      { pq[i], pq[j] = pq[j], pq[i] }
func (pq *PriorityQueue) Push(x any)        { *pq = append(*pq, x.(Item)) }
func (pq *PriorityQueue) Pop() any {
	old := *pq
	n := len(old)
	it := old[n-1]
	*pq = old[:n-1]
	return it
}
func (pq PriorityQueue) MinDist() int64 {
	if len(pq) == 0 {
		return inf()
	}
	return pq[0].dist
}

// ---------- Helpers ----------

func inf() int64 { return 1<<63 - 1 }

// Reconstruct s -> meet using parentF, and meet -> t using parentB (on reverse search)
//func buildPath(parentF, parentB []int, s, t, meet int) []int {
func buildPath(parentF, parentB map[int]int, s, t, meet int) []int {
	// forward part: s ... meet
	fwd := []int{}
	for v := meet; v != -1; v = parentF[v] {
		fwd = append(fwd, v)
		fwd = append(fwd, v)
		if v == s {
			break
		}
	}
	if fwd[len(fwd)-1] != s {
		return nil
	}
	// reverse fwd to get s..meet
	for i, j := 0, len(fwd)-1; i < j; i, j = i+1, j-1 {
		fwd[i], fwd[j] = fwd[j], fwd[i]
	}

	// backward part: meet ... t
	// parentB[x] is the predecessor of x in the backward search
	// (i.e., in reversed graph), so following parentB from meet walks toward t.
	bwd := []int{}
	for v := parentB[meet]; v != -1; v = parentB[v] {
		bwd = append(bwd, v)
		if v == t {
			break
		}
	}
	if len(bwd) > 0 && bwd[len(bwd)-1] != t {
		return nil
	}

	return append(fwd, bwd...)
}

// BiDijkstra computes data structures from which a least-cost path can be constructed
// based on shortest path exploration forward from the source and shortest path exploration backwards
// from the destination
func BiDijkstra(gF, gR Graph, s, t int) (best int64, meet int, parentF, parentB map[int]int) {
	//n := len(gF)
	best = inf()
	meet = -1

	/*
	distF := make([]int64, n)
	distB := make([]int64, n)
	parentF = make([]int, n)
	parentB = make([]int, n)
	visF := make([]bool, n)
	visB := make([]bool, n)
	*/

	distF := make(map[int]int64)
	distB := make(map[int]int64)
	parentF = make(map[int]int)
	parentB = make(map[int]int)
	visF := make(map[int]bool)
	visB := make(map[int]bool)

	for i := range gF {
	//for i := 0; i < n; i++ {
		distF[i], distB[i] = inf(), inf()
		parentF[i], parentB[i] = -1, -1
	}

	distF[s] = 0
	distB[t] = 0

	pqF := &PriorityQueue{}
	pqB := &PriorityQueue{}
	heap.Init(pqF)
	heap.Init(pqB)
	heap.Push(pqF, Item{node: s, dist: 0})
	heap.Push(pqB, Item{node: t, dist: 0})

	relaxBest := func(v int) {
		if distF[v] != inf() && distB[v] != inf() {
			d := distF[v] + distB[v]
			if d < best {
				best = d
				meet = v
			}
		}
	}

	for pqF.Len() > 0 || pqB.Len() > 0 {
		// Stopping rule: if the smallest possible new path
		// can't beat what we already have, we're done.
		if pqF.MinDist() + pqB.MinDist() > best {
			break
		}

		// Expand the side with the smaller frontier key
		if pqF.MinDist() <= pqB.MinDist() {
			// forward step
			cur := heap.Pop(pqF).(Item)
			u := cur.node
			if cur.dist != distF[u] {
				continue
			}
			if visF[u] {
				continue
			}
			visF[u] = true

			relaxBest(u)

			for _, e := range gF[u] {

				// skip inactive edges
				if !e.Active {
					continue
				}
				nd := distF[u] + e.weight
				if nd < distF[e.to] {
					distF[e.to] = nd
					parentF[e.to] = u
					heap.Push(pqF, Item{node: e.to, dist: nd})
				}
			}
		} else {
			// backward step on reversed graph
			cur := heap.Pop(pqB).(Item)
			u := cur.node
			if cur.dist != distB[u] {
				continue
			}
			if visB[u] {
				continue
			}
			visB[u] = true

			relaxBest(u)

			for _, e := range gR[u] { // edges in reversed graph
				if !e.Active {
					continue
				}

				nd := distB[u] + e.weight
				if nd < distB[e.to] {
					distB[e.to] = nd
					parentB[e.to] = u
					heap.Push(pqB, Item{node: e.to, dist: nd})
				}
			}
		}
	}

	return best, meet, parentF, parentB
}


// buildconnGraph creates the forward and backward graph for the min-cost path calculation
func buildconnGraph(edges map[int][]int) []Graph {
	// forward graph
	// gF    := make(Graph, nodes)
	// gR    := make(Graph, nodes)
	gF    := make(map[int][]Edge)
	gR    := make(map[int][]Edge)

	nodeList := make([]int, 0)
	for nodeID := range edges {
		nodeList = append(nodeList, nodeID)
	}
	sort.Ints(nodeList)

	for _, nodeID := range nodeList {
		gF[nodeID] = make([]Edge,0)
		gR[nodeID] = make([]Edge,0)
	}

	for _, nodeID := range nodeList {
		edgeList := edges[nodeID]
		for _, nbrID := range edgeList {
			wgt := int64(0)
			if directedIDToDevID[nodeID] != directedIDToDevID[nbrID] {
				wgt = 1
			}
			weightedEdge := Edge{to: nbrID, weight: wgt, Active: true}
			gF[nodeID] = append(gF[nodeID], weightedEdge)

			weightedEdge = Edge{to: nodeID, weight: wgt, Active: true}
			gR[nbrID] = append(gR[nbrID], weightedEdge)
		}
	}
	connGraphBuilt = true
	return []Graph{gF, gR}
}

func activateEdge(gF, gR Graph, srcIntrfcID, dstIntrfcID, netID int) {
	// find the egress side of srcIntrfcID in the directed graph
	directedSrcID, found_src := egressIntrfcIDByIntrfcID[srcIntrfcID]	

	// find the ingress side of dstIntrfcID in the directed graph
	directedDstID, found_dst := ingressIntrfcIDByIntrfcID[dstIntrfcID]	

	if !found_src || !found_dst {
		panic("interfaces not found in directed graph")
	}

	_, present_s := gF[directedSrcID]
	_, present_d := gF[directedDstID]
	if !present_s || !present_d {
		panic("directed interface nodes not found in directed graph")
	}
}


type PlannedRoute struct {
	Name  string `json:"name" yaml:"name"`
	Desc  string `json:"desc" yaml:"desc"`
	Src   string `json:"src" yaml:"src"`
	Dst   string `json:"dst" yaml:"dst"`
	Steps string `json:"steps" yaml:"steps"`
}

type PlannedRouteStruct struct {
	Routes []PlannedRoute `json:"routes" yaml:"routes"`
}
 
var PlannedRoutes *PlannedRouteStruct
var EmptyPlannedRoutes = PlannedRouteStruct{ Routes: []PlannedRoute{}}

// ReadRoutesMap deserializes a byte slice holding a list of route specifications
// If the input argument of dict (those bytes) is empty, the file whose name is given is read
// to acquire them.  A deserialized representation is returned, or an error if one is generated
// from a file read or the deserialization.
//
func ReadRoutesMap(filename string, useYAML bool, dict []byte) (*PlannedRouteStruct, error) {
	var err error

	// if the dict slice of bytes is empty we get them from the file whose name is an argument
	if len(dict) == 0 {

		// no routes file being present is OK, just return an empty Routes structure
		_, err := os.Stat(filename)
		if err != nil { 
			PlannedRoutes = &EmptyPlannedRoutes
			return &EmptyPlannedRoutes, nil
		}

		dict, err = os.ReadFile(filename)
		if err != nil {
			panic(err)
		}	
	}

	example := PlannedRouteStruct{}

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

func isValidIP(ipString string) bool {
	ip := net.ParseIP(ipString)
	return ip != nil
}

func createPlannedRoutes(pr *PlannedRouteStruct) error {
	re := regexp.MustCompile(`\s+`)
	errs := []string{}

	for _, route := range pr.Routes {
		steps := strings.Split(route.Steps,",")
		for idx := 0; idx< len(steps); idx++ {
			steps[idx] = re.ReplaceAllString(steps[idx],"")
		}

        // if the source is an IP address we need to find the device
        // that holds the interface to which the IP address is bound
        srcDevName := route.Src
		srcIntrfc := false
        if isValidIP(route.Src) {
			_, present := ActivePortal.IPToName.NameByIntIP[route.Src]
			if !present {
				errs = append(errs, fmt.Sprintf("planned route source IP %s not known to simulation", route.Src))
			}
			srcDevName = ActivePortal.IPToName.NameByIntIP[route.Src]
			srcIntrfc = true
        } 
		srcDev, present := TopoDevByName[srcDevName]
		if !present {
			errs = append(errs, fmt.Sprintf("planned route source device name %s not known to simulation", route.Src))
		}
		srcDevID := srcDev.DevID() 

        // if the destination is an IP address we need to find the device
        // that holds the interface to which the IP address is bound
        dstDevName := route.Dst
		dstIntrfc := false
        if isValidIP(route.Dst) {
            _, present := ActivePortal.IPToName.NameByIntIP[route.Dst] 
			if !present {
				errs = append(errs, fmt.Sprintf("planned route destination IP %s not known to simulation", route.Dst))
			}
			dstDevName = ActivePortal.IPToName.NameByIntIP[route.Dst]
			dstIntrfc = true
        }
        dstDev, present := TopoDevByName[dstDevName]
		if !present {
			errs = append(errs, fmt.Sprintf("planned route destination device name %s not known to simulation", route.Dst))
		}
        dstDevID := dstDev.DevID() 
		endpoints := rtEndpts{srcID: srcDevID, dstID: dstDevID, srcIntrfc:srcIntrfc, dstIntrfc:dstIntrfc}

        devs := []int{srcDevID}
 
        // if the route is a sequence of networks we need to find the devices
        // between then
        if route.Desc == "network" {
            // the first item in the network list is the network in which the source device
            // approaches the sequence of networks, the last item is holds the network with the destination
            //  For adjacent networks in the sequence find a device that spans them
            for idx:= 1; idx<len(steps); idx++ {
                rtrID, err := spanningRtr(steps[idx-1], steps[idx])  

				if err != nil {
					errs = append(errs, fmt.Sprintf("no device spanning networks %s and %s found processing planned route",
						steps[idx-1], steps[idx]))
				} else {
					devs = append(devs, rtrID)
				}
			}
			devs = append(devs, dstDevID)
        } else {
			// for a device sequence the first id is the source and the last id is the target
			for idx := 1; idx<len(steps); idx++ {
				dev, present := TopoDevByName[steps[idx]]
				if !present {
					errs = append(errs, fmt.Sprintf("device name %s in planned route not known to simulator", steps[idx]))	
				}
				devID := dev.DevID()
				devs = append(devs, devID)
			}
		} 

		// turn the sequence of device ids into a route
		routePlan := make([]intrfcsToDev, 0)

		// touch each device named in the route discovered from the graph analysis
		for idx := 1; idx < len(devs); idx++ {

			// what's the ID of the device at this step of the route?
			devID := devs[idx]

			// what are the identities of the interface out of which the devs passes
			// from the previous device and the interface into which the devs passes to reach devID
			srcIntrfcID, dstIntrfcID := intrfcsBetween(devs[idx-1], devID)
			networkID := IntrfcByID[ dstIntrfcID ].Faces.Number

			istp := intrfcsToDev{srcIntrfcID: srcIntrfcID, dstIntrfcID: dstIntrfcID, 
				netID: networkID, devID: devID}
			routePlan = append(routePlan, istp)

			// remember the key used to cache this devs
			edgeIntrfcs := intPair{i:srcIntrfcID, j:dstIntrfcID}
			_, present := RoutesOnEdge[edgeIntrfcs]
			if !present {
				RoutesOnEdge[edgeIntrfcs] = make([]rtEndpts,0)
			}
			RoutesOnEdge[edgeIntrfcs] = append(RoutesOnEdge[edgeIntrfcs], endpoints)
		}
		pcktRtCache[endpoints] = &routePlan
	}
	if len(errs) > 0 {
		return fmt.Errorf(strings.Join(errs, ","))
	}
	return nil
}
