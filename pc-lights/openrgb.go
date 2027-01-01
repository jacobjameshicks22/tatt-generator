package main

// Minimal client for the OpenRGB SDK network protocol (TCP, default port 6742).

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

const (
	pktControllerCount = 0
	pktControllerData  = 1
	pktProtocolVersion = 40
	pktSetClientName   = 50
	pktDeviceListDirty = 100
	pktUpdateLEDs      = 1050
	pktUpdateMode      = 1101

	// Highest protocol version this client speaks. Newer servers fall back to it.
	maxProtocol = 3

	flagHasSpeed      = 1 << 0
	flagHasBrightness = 1 << 4

	colorModeNone     = 0
	colorModePerLED   = 1
	colorModeSpecific = 2
)

type Color struct{ R, G, B uint8 }

type Mode struct {
	Name          string
	Value         int32
	Flags         uint32
	SpeedMin      uint32
	SpeedMax      uint32
	BrightnessMin uint32
	BrightnessMax uint32
	ColorsMin     uint32
	ColorsMax     uint32
	Speed         uint32
	Brightness    uint32
	Direction     uint32
	ColorMode     uint32
	Colors        []Color
}

type Device struct {
	Name       string
	Vendor     string
	Type       int32
	ActiveMode int
	Modes      []Mode
	Zones      []string
	NumLEDs    int
}

type Client struct {
	conn    net.Conn
	version uint32
	dirty   bool // server announced that its device list changed
}

func Dial(addr string) (*Client, error) {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn}
	if err := c.send(0, pktSetClientName, []byte("PC Lights Remote\x00")); err != nil {
		conn.Close()
		return nil, err
	}
	// Very old servers never answer the version request; treat that as version 0.
	if err := c.send(0, pktProtocolVersion, u32(maxProtocol)); err != nil {
		conn.Close()
		return nil, err
	}
	if data, err := c.recv(pktProtocolVersion, 2*time.Second); err == nil && len(data) >= 4 {
		c.version = min(binary.LittleEndian.Uint32(data), maxProtocol)
	} else if err != nil && !isTimeout(err) {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) Close() { c.conn.Close() }

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

func (c *Client) send(dev uint32, id uint32, data []byte) error {
	buf := make([]byte, 16, 16+len(data))
	copy(buf, "ORGB")
	binary.LittleEndian.PutUint32(buf[4:], dev)
	binary.LittleEndian.PutUint32(buf[8:], id)
	binary.LittleEndian.PutUint32(buf[12:], uint32(len(data)))
	c.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_, err := c.conn.Write(append(buf, data...))
	return err
}

// recv reads packets until one with the wanted id arrives.
func (c *Client) recv(want uint32, timeout time.Duration) ([]byte, error) {
	c.conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		hdr := make([]byte, 16)
		if _, err := io.ReadFull(c.conn, hdr); err != nil {
			return nil, err
		}
		if string(hdr[:4]) != "ORGB" {
			return nil, errors.New("not an OpenRGB server (bad packet header)")
		}
		id := binary.LittleEndian.Uint32(hdr[8:])
		size := binary.LittleEndian.Uint32(hdr[12:])
		if size > 16<<20 {
			return nil, errors.New("oversized packet from OpenRGB")
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(c.conn, data); err != nil {
			return nil, err
		}
		if id == pktDeviceListDirty {
			c.dirty = true
		}
		if id == want {
			return data, nil
		}
	}
}

func (c *Client) Devices() ([]Device, error) {
	c.dirty = false
	if err := c.send(0, pktControllerCount, nil); err != nil {
		return nil, err
	}
	data, err := c.recv(pktControllerCount, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if len(data) < 4 {
		return nil, errors.New("short controller count reply")
	}
	n := binary.LittleEndian.Uint32(data)
	devs := make([]Device, 0, n)
	for i := uint32(0); i < n; i++ {
		var req []byte
		if c.version >= 1 {
			req = u32(c.version)
		}
		if err := c.send(i, pktControllerData, req); err != nil {
			return nil, err
		}
		data, err := c.recv(pktControllerData, 5*time.Second)
		if err != nil {
			return nil, err
		}
		d, err := parseDevice(data, c.version)
		if err != nil {
			return nil, fmt.Errorf("device %d: %w", i, err)
		}
		devs = append(devs, d)
	}
	return devs, nil
}

func (c *Client) UpdateLEDs(dev int, col Color, count int) error {
	body := make([]byte, 0, 6+4*count)
	body = append(body, u32(uint32(6+4*count))...)
	body = binary.LittleEndian.AppendUint16(body, uint16(count))
	for i := 0; i < count; i++ {
		body = append(body, col.R, col.G, col.B, 0)
	}
	return c.send(uint32(dev), pktUpdateLEDs, body)
}

func (c *Client) UpdateMode(dev, idx int, m Mode) error {
	block := packMode(m, c.version)
	body := make([]byte, 0, 8+len(block))
	body = append(body, u32(uint32(8+len(block)))...)
	body = append(body, u32(uint32(idx))...)
	body = append(body, block...)
	return c.send(uint32(dev), pktUpdateMode, body)
}

// ---- wire format ----

type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil || n < 0 || n > len(r.b) {
		if r.err == nil {
			r.err = errors.New("truncated data")
		}
		return make([]byte, max(n, 0))
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}
func (r *reader) u16() uint16 { return binary.LittleEndian.Uint16(r.take(2)) }
func (r *reader) u32() uint32 { return binary.LittleEndian.Uint32(r.take(4)) }
func (r *reader) str() string {
	n := int(r.u16())
	if r.err != nil {
		return ""
	}
	return strings.TrimRight(string(r.take(n)), "\x00")
}
func (r *reader) colors() []Color {
	n := int(r.u16())
	if r.err != nil || n*4 > len(r.b) {
		r.err = errors.New("truncated data")
		return nil
	}
	out := make([]Color, n)
	for i := range out {
		c := r.take(4)
		out[i] = Color{c[0], c[1], c[2]}
	}
	return out
}

func parseDevice(data []byte, version uint32) (Device, error) {
	r := &reader{b: data}
	var d Device
	r.u32() // total size
	d.Type = int32(r.u32())
	d.Name = r.str()
	if version >= 1 {
		d.Vendor = r.str()
	}
	r.str() // description
	r.str() // firmware version
	r.str() // serial
	r.str() // location
	numModes := int(r.u16())
	d.ActiveMode = int(int32(r.u32()))
	for i := 0; i < numModes && r.err == nil; i++ {
		var m Mode
		m.Name = r.str()
		m.Value = int32(r.u32())
		m.Flags = r.u32()
		m.SpeedMin = r.u32()
		m.SpeedMax = r.u32()
		if version >= 3 {
			m.BrightnessMin = r.u32()
			m.BrightnessMax = r.u32()
		}
		m.ColorsMin = r.u32()
		m.ColorsMax = r.u32()
		m.Speed = r.u32()
		if version >= 3 {
			m.Brightness = r.u32()
		}
		m.Direction = r.u32()
		m.ColorMode = r.u32()
		m.Colors = r.colors()
		d.Modes = append(d.Modes, m)
	}
	numZones := int(r.u16())
	for i := 0; i < numZones && r.err == nil; i++ {
		d.Zones = append(d.Zones, r.str())
		r.take(16)       // type, leds_min, leds_max, leds_count
		if r.u16() > 0 { // matrix map: height, width, then height*width entries
			h, w := uint64(r.u32()), uint64(r.u32())
			if h*w > uint64(len(r.b)/4) {
				r.err = errors.New("truncated data")
				break
			}
			r.take(int(h * w * 4))
		}
	}
	numLEDs := int(r.u16())
	for i := 0; i < numLEDs && r.err == nil; i++ {
		r.str()
		r.u32()
	}
	d.NumLEDs = numLEDs
	if r.err != nil {
		return d, r.err
	}
	if d.ActiveMode < 0 || d.ActiveMode >= len(d.Modes) {
		d.ActiveMode = 0
	}
	return d, nil
}

func packMode(m Mode, version uint32) []byte {
	var b []byte
	b = binary.LittleEndian.AppendUint16(b, uint16(len(m.Name)+1))
	b = append(b, m.Name...)
	b = append(b, 0)
	put := func(v uint32) { b = binary.LittleEndian.AppendUint32(b, v) }
	put(uint32(m.Value))
	put(m.Flags)
	put(m.SpeedMin)
	put(m.SpeedMax)
	if version >= 3 {
		put(m.BrightnessMin)
		put(m.BrightnessMax)
	}
	put(m.ColorsMin)
	put(m.ColorsMax)
	put(m.Speed)
	if version >= 3 {
		put(m.Brightness)
	}
	put(m.Direction)
	put(m.ColorMode)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(m.Colors)))
	for _, c := range m.Colors {
		b = append(b, c.R, c.G, c.B, 0)
	}
	return b
}
