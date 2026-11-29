package cordon

// MemoryPressure is a host's memory pressure level as macOS reports it in
// kern.memorystatus_vm_pressure_level, which reads the same inside a launch
// as outside it (docs/spikes/cordoned-shared-host.md, item 9). A host whose
// level isn't normal takes no new launch under the cordon.
type MemoryPressure int

// MemoryPressureNormal is the one level that holds nothing.
const MemoryPressureNormal MemoryPressure = 1

// Normal reports whether the level holds nothing. Every other value, one the
// kernel doesn't define included, withholds new launches.
func (p MemoryPressure) Normal() bool { return p == MemoryPressureNormal }
