package mrnes

// pcap.go holds data and methods that support introduction of PCAP packets into the
// simulator from files or external sources

import (
	"fmt"
	"github.com/iti/evt/evtm"
	"github.com/iti/evt/vrtime"
	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
    "github.com/google/gopacket/pcap"
    "encoding/binary"
    "strconv"
	"os"
    "io"
    "bytes"
	"syscall"
	"log"
	"net"
)

// CaptureHdr holds key elements of a PCAP's metadata. A socket connection to
// the simulator holds an instances of CaptureHdr, concatenated with 
// the data frame of the packet itself.   The Time attribute is the Unix epoch,
// measured in microseconds.   This implies that some processing is required by
// code that sends packets captured as PCAP to create a CaptureHdr, as the time
// expression in a PCAP format is different (seconds and microseconds).   There are
// different formats for PCAP packets and so the simulator defines the standard that
// it needs and puts the responsibility on the user to understand what PCAP format
// they have.
type CaptureHdr struct {
    Time int64               // microseconds since Unix started
    CaptureLength   uint32   // number of bytes physically in data field
    Length          uint32   // length in bytes of packet represented
}

type IPHdr struct {
    SrcIP string
    DstIP string
    SrcPort int
    DstPort int
}

// used when the unix file is used as the socket interface
var socketFileName string 

// struct that is created for each PCAP reader that uses a socket.
// Main role is is to hold the system variables needed to read the socket,
// and track the number of packets received
type socketPCAPReader struct {
	Listener net.Listener
	Conn net.Conn
    FirstPcktUnixTime int64     // time since Unix epoch in micro-seconds
	PcktsRead int
}

// struct that is created for each PCAP reader that reads in packets from a file.
// Main role is to hold the system variables needed to read the socket, and
// track the number of packets received
type filePCAPReader struct {
    PCAPHandle *pcap.Handle
    PcktChan chan gopacket.Packet
	PcktsRead int
}

// GetPCAPCaptureInfo accepts a byte slice that holds the variables of
// a CaptureHdr, create said header, and return it.  
// The user needs to also specify whether the bytes are in little endian and
// big endian order
func GetPCAPCaptureInfo(bfr []byte, littleEndian bool) CaptureHdr {
    bfrTime  := bfr[:8]
    bfrCap  := bfr[8:12]
    bfrLen  := bfr[12:16]

    if littleEndian {
        Time := int64(binary.LittleEndian.Uint64(bfrTime))
        WireLen := binary.LittleEndian.Uint32(bfrLen)
        CaptureLen := binary.LittleEndian.Uint32(bfrCap)
        return CaptureHdr{Time:Time, CaptureLength: CaptureLen, Length: WireLen} 
    } else {
        Time := int64(binary.LittleEndian.Uint64(bfrTime))
        CaptureLen := binary.BigEndian.Uint32(bfrCap)
        WireLen := binary.BigEndian.Uint32(bfrLen)
        return CaptureHdr{Time:Time, CaptureLength: CaptureLen, Length: WireLen} 
    }
} 

// CreateSocketPCAPReader is a constructor of a struct that holds system
// variables used to read packets, and keep track of the number of packets read from a socket.
// It is a method for the FeedDesc struct that holds configuration information about the packet feed.
func (fdp *FeedDesc) CreateSocketPCAPReader(evtMgr *evtm.EventManager, isUnix bool) *socketPCAPReader {
	spr := new(socketPCAPReader)

    // the owning FeedDesc struct has not yet had its two channels created.
    fdp.FeedRelease = make(chan bool)
    fdp.SimRelease = make(chan bool)

    // no packets read yet.  Means that when the first packet comes in we can recognized
    // that it is the first and remember its arrival time relative to the unix epoch
    spr.PcktsRead = 0
 
    var err error

    // code used when the socket is file-based, internal to the computer.
    // some changes needed when the socket is network based. TBD.
	if isUnix {

        // the simulation needs to run and clear the socket file path
        // before any client is stood up to send packets
		os.Remove(fdp.SrcSpec)

        // create the socket listening activity
		spr.Listener, err = net.Listen("unix", fdp.SrcSpec)
		if err != nil {
			log.Fatal(err)
		}

        fmt.Println("Created Listener")
	} else {
        panic("non-Unix domain sockets not yet implemented")
    } 

	// stall the simulation advance at 'now' (supposed to be time zero) until
    // the first packet arrives to establish the first packet time.  Include the
    // channel on which SimPause will block until the arrival of the first message is 
    // scheduled 
	evtMgr.Schedule(fdp.SimRelease, nil, SimPause, vrtime.SecondsToTime(0.0))	

    // this goroutine executes concurrently with the simulator, looking for message arrivals
    // on the socket established by the creating 	
    go func() {

        // Accept an incoming connection.  This will block until there is one, or an error is returned.
        // Remember the connection in the SocketPCAPReader struct
        var err error
        spr := fdp.SocketRdr

        spr.Conn, err = spr.Listener.Accept()
        if err != nil {
            if err == syscall.EINVAL || err == syscall.EADDRINUSE { 
                fmt.Println("End of Connection")
                return 
            } 
            return
         }

        // connection is established, now loop on each message sent.
        // Once the client drops the connection, the Read statement will return EOF 
        for {
            // Create a buffer for incoming data. 2^12 is bigger than an ordinary ethernet frame 
            bfr := make([]byte, 1<<12)

            fmt.Println("Blocking on socket read")
            numToRead, err := spr.Conn.Read(bfr)
            if err != nil && err != io.EOF {
                panic(err) 
            }

            if err != nil && err == io.EOF {
                fmt.Println("EOF of socket observed")
                fdp.SimRelease <- true
                return
            } 

            if numToRead == 0 {
                fmt.Println("No bytes read from socket")
                return
            }

            hdr := GetPCAPCaptureInfo(bfr, true) 

            // if we have not yet read a packet we need to record the first packet time
            if spr.PcktsRead == 0 {
                fdp.FirstPcktUnixTime = hdr.Time
            }
            // ensures we'll set fdp.FirstPcktUnixTime
            spr.PcktsRead += 1

            // this will schedule an event to handle the arrival at some arrival time,
            // an event handler that after performing the scheduling will signal through 
            // ack that the next packet can be obtained
                       
	        pcktSimTime := fdp.convertFeedTime(hdr.Time, fdp.FirstPcktUnixTime)

            fdp.distPCAP(evtMgr, bfr, pcktSimTime)

            // schedule a simulation pause to occur immediately after the execution
            // of the packet delivery, to await arrival of the next message to advance
            evtMgr.Schedule(fdp.SimRelease, nil, SimPause, vrtime.SecondsToTime(pcktSimTime))

            // release the event handler waiting for the scheduling of distPCAP to complete
            fdp.SimRelease <- true
        }
    }()
	return spr
}

// CreateFilePCAPReader is a constructor of a struct that holds system
// variables used to read packets, and keep track of the number of packets read from a file.
// It is a method for the FeedDesc struct that holds configuration information about the packet feed.
func (fdp *FeedDesc) CreateFilePCAPReader(evtMgr *evtm.EventManager) *filePCAPReader {
	fpr := new(filePCAPReader)
    fpr.PcktsRead = 0

    // check for presence of input file
    var err error
	_, err = os.Stat(fdp.SrcSpec) 
    if err != nil {
        panic(fmt.Errorf("unable to open pcap file %s", fdp.SrcSpec))
    } 

    // Open the PCAP file 
	handle, err := pcap.OpenOffline(fdp.SrcSpec)
	if err != nil {
	    panic(err)	
	}

    // save the handle in the filePCAPReader struct
	fpr.PCAPHandle = handle
   
    // create variables used to extract packets from the file 
    pcktSource := gopacket.NewPacketSource(handle, handle.LinkType())
    pcktChan   := pcktSource.Packets() 

    // get the first packet
    packet, ok := <- pcktChan
    if !ok {
        fmt.Printf("Unable to read packet from %s, skipping pcap input\n", fdp.SrcSpec)
        return nil
    }

    // save the packet channel in the filePCAPReader struct
    fpr.PcktChan = pcktChan

    // get and remember the first packet's capture time in micro-seconds since Unix epoch
    fdp.FirstPcktUnixTime = packet.Metadata().CaptureInfo.Timestamp.UnixMicro()
 
	// schedule the first packet's injection into the network, at the specified virtual first packet
    // start time 
	evtMgr.Schedule(fdp, packet, fpr.InjectPCAP, vrtime.SecondsToTime(fdp.Start))	

	return fpr
}

// InjectPCAP is used when PCAP packets are read from a file.  
// It injects the passed packet into the simulator, at the time of the event handler execution 
func (fpr *filePCAPReader) InjectPCAP(evtMgr *evtm.EventManager, context any, data any) any {
    fdp  := context.(*FeedDesc)
    pckt := data.(gopacket.Packet)

    // get the packet length
    meta := pckt.Metadata()
    caplen := uint32(meta.CaptureInfo.CaptureLength)
    orglen := uint32(meta.Length)
    pcktLen := len(pckt.Data())+16
    orgArrival := meta.CaptureInfo.Timestamp.UnixMicro()

    // put the header in the first 16 bytes
    var senddata = make([]byte, pcktLen)

    // get the byte slice representation of the captured length
    // and copy into the senddata slice
    buff := new(bytes.Buffer)
    err := binary.Write(buff, binary.LittleEndian, caplen)
    if err != nil {
        panic(err)
    }
    copy(senddata[8:], buff.Bytes())

    // get the byte slice representation of the original length
    // and copy into the senddata slice
    buff = new(bytes.Buffer)
    err = binary.Write(buff, binary.LittleEndian, orglen)
    if err != nil {
        panic(err)
    }
    copy(senddata[12:], buff.Bytes())

    // copy the data frame from the packet into the senddata slice
    copy(senddata[16:], pckt.Data())

    // put the sim arrival time into the packet header
    buff = new(bytes.Buffer)

    simArrival := fdp.convertFeedTime(orgArrival, fdp.FirstPcktUnixTime)
    binary.Write(buff, binary.LittleEndian, simArrival)

    copy(senddata[0:8], buff.Bytes())

    // schedule the arrival of the packet in the network
    fdp.distPCAP(evtMgr, senddata, simArrival)
    fpr.PcktsRead += 1

    // look for the next packet and if present schedule its arrival 
    nxtPckt, ok := <- fdp.FileRdr.PcktChan

    if ok {
        // nxtPckt has the next packet, in pcap format.  Figure out the virtual arrival time
        orgArrival = nxtPckt.Metadata().CaptureInfo.Timestamp.UnixMicro()

        // covertFeedTime turns the observed arrival time into a virtual simulation time
        simArrival = fdp.convertFeedTime(orgArrival, fdp.FirstPcktUnixTime)

        // for scheduling, compute how far into the future (relative to virtual now) the arrival is
        simDelta  := simArrival-evtMgr.CurrentSeconds()

        // schedule the injection of the next packet into the network 
        evtMgr.Schedule(fdp, nxtPckt, fpr.InjectPCAP, vrtime.SecondsToTime(simDelta)) 
    }
    return nil
}


// convertFeedTime computes the simulation time associated with
// an observed packet arrival time
func (fdp *FeedDesc) convertFeedTime(ft, baseTime int64) float64 {
    offset := float64(ft-baseTime)/1e6
    return fdp.Start+offset*fdp.Dilation
}

// distPCAP transforms the send/receive coordinates of a packet into
// the simulation model coordinates and schedules entry of the packet
// into the simulated network
func (fdp *FeedDesc) distPCAP(evtMgr *evtm.EventManager, bfr []byte, pcktSimTime float64) bool {

    // extract message length from header
	hdr := GetPCAPCaptureInfo(bfr, true) 
    msgLen := hdr.Length

    // transform the data portion of the byte slice into a gopacket
    // in order to extract the IP/{TCP,UDP} information
	msg := bfr[16:]
	pckt := gopacket.NewPacket(msg, layers.LayerTypeEthernet, gopacket.Default)

    // transform the current simulation time (when the packet is injected into the network)
    // as the time in the message header
    timeInMusec := uint64(evtMgr.CurrentSeconds()*1e6)
    timeInBytes := make([]byte,8)

    binary.LittleEndian.PutUint64(timeInBytes, timeInMusec)
    for idx:=0; idx<8; idx +=1 {
        bfr[idx] = timeInBytes[idx]
    } 

    // transform the IP addresses from the PCAP packets to IP addresses used within simulator
	var srcIP string
	var dstIP string
    var srcPort int
    var dstPort int
    
	if ipLayer := pckt.Layer(layers.LayerTypeIPv4); ipLayer != nil {
		ip, _ := ipLayer.(*layers.IPv4)
		srcIP = ip.SrcIP.String()
		dstIP = ip.DstIP.String()
	}

    // at this layer we don't care whether the protocol is TCP or UDP, but do want
    // the port numbers
    if tcpLayer := pckt.Layer(layers.LayerTypeTCP); tcpLayer != nil {
        tcp, _ := tcpLayer.(*layers.TCP)
        srcPort = int(tcp.SrcPort)
        dstPort = int(tcp.DstPort)
    }

    if udpLayer := pckt.Layer(layers.LayerTypeUDP); udpLayer != nil {
        udp, _ := udpLayer.(*layers.UDP)
        srcPort = int(udp.SrcPort)
        dstPort = int(udp.DstPort)
    }

	// look up endpoint	that is home to the interface with the source IP address
	srcDevName, srcPresent := ActivePortal.IPToName.NameByExtIP[srcIP]
    srcExpected := false
    var intSrcIP string
    var srcIPStr string
    var srcEndpt *endptDev
    if srcPresent {
        intSrcIP = ActivePortal.IPToName.IntIPByExtIP[srcIP]
        srcIPStr = intSrcIP+":"+strconv.Itoa(srcPort)
	    srcEndpt = EndptDevByName[srcDevName]	
    
        // check whether the endpoint will accept external feeds as source
        _, srcExpected = srcEndpt.EndptState.ExternSrc[srcIPStr]
        if !srcExpected {
            srcExpected = srcEndpt.EndptState.ExternSrc[srcIP]
        } 
    }

	// look up endpoint	that is home to the interface with the destination IP address
	dstDevName, dstPresent := ActivePortal.IPToName.NameByExtIP[dstIP]
    var intDstIP string
    var dstIPStr string
    var dstEndpt *endptDev
    if dstPresent {
        intDstIP = ActivePortal.IPToName.IntIPByExtIP[dstIP]
        dstIPStr = intDstIP+":"+strconv.Itoa(dstPort)
	    dstEndpt = EndptDevByName[dstDevName]	
    }

    IPStr := srcIPStr+","+dstIPStr

    // if a source entry point is found schedule the source entry event handler
    if srcPresent && srcExpected {
        evtMgr.Schedule(IPStr, bfr, dstEndpt.EndptState.ExternSrcArrival, vrtime.SecondsToTime(0.0))
        return true
    }

    // otherwise, if the source is not present and a destination entry point is found, schedule, 
    // the destination entry event handler
    if !srcPresent && dstPresent {
        evtMgr.Schedule(IPStr, bfr, dstEndpt.EndptState.ExternDstArrival, vrtime.SecondsToTime(0.0))
        return true
    }

    // if the source is present and the destination is present, schedule a network injection 
    if srcPresent && dstPresent {
        // create an return structure
        rdNull := RtnDesc{} 
        rdRtn  := RtnDesc{Cxt: IPStr, EvtHdlr: dstEndpt.EndptState.ExternDstArrival}
        rtns   := RtnDescs{Rtn: &rdRtn, Src: &rdNull, Dst: &rdNull, Loss: &rdNull}

        connectID := ActivePortal.Arrive(rtns, 1)

        connDesc := new(ConnDesc)
        connDesc.Type = DiscreteConn
        connDesc.Latency = Simulate
        connDesc.Action = None

        IDs := NetMsgIDs{ExecID: ActivePortal.NewExecID() ,FlowID: 0 ,ConnectID: connectID }
       
        ipHdr := IPHdr{SrcIP: intSrcIP, SrcPort:srcPort, DstIP: intDstIP, DstPort: dstPort}

        metaData := make(map[string]string)
        metaData["pcap"] = "true"

        ActivePortal.EnterNetwork(expEvtMgr, srcDevName, dstDevName, int(msgLen),
            connDesc, IDs, rtns, &ipHdr, float64(0.0), 0, false, 0, bfr, metaData)

        return true
    }
    // don't know what to do with this packet so drop it
    return false
}

