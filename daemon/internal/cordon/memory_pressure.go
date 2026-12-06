package cordon

type MemoryPressure int

const MemoryPressureNormal MemoryPressure = 1

func (p MemoryPressure) Normal() bool { return p == MemoryPressureNormal }
