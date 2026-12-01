import CoreBluetooth
import Foundation

private let deviceInformationServiceUUID = CBUUID(string: "180A")
private let batteryServiceUUID = CBUUID(string: "180F")
private let modelNumberUUID = CBUUID(string: "2A24")
private let pnpIDUUID = CBUUID(string: "2A50")
private let batteryLevelUUID = CBUUID(string: "2A19")

private enum BatteryReadEvent: Int32 {
    case value = 1
    case unavailable = 2
}

private enum BatteryReadStatus {
    static let finalValue: Int32 = 0
    static let unavailable: Int32 = -1
}

private final class BatteryReadRegistry: @unchecked Sendable {
    static let shared = BatteryReadRegistry()

    private let lock = NSLock()
    private var nextHandle: UInt64 = 1
    private var reads: [UInt64: ConnectedBatteryRead] = [:]

    func start(context: UInt64, callback: MiMacATVVEventCallback) -> UInt64 {
        lock.lock()
        guard nextHandle != 0 else {
            lock.unlock()
            return 0
        }
        let handle = nextHandle
        nextHandle &+= 1
        let read = ConnectedBatteryRead(handle: handle, context: context, callback: callback)
        reads[handle] = read
        lock.unlock()
        read.start()
        return handle
    }

    func get(_ handle: UInt64) -> ConnectedBatteryRead? {
        lock.lock()
        defer { lock.unlock() }
        return reads[handle]
    }

    func remove(_ handle: UInt64, matching read: ConnectedBatteryRead) {
        lock.lock()
        defer { lock.unlock() }
        if reads[handle] === read {
            reads.removeValue(forKey: handle)
        }
    }

    func cancel(_ handle: UInt64) -> Int32 {
        guard let read = get(handle) else { return 0 }
        remove(handle, matching: read)
        read.cancel()
        return 0
    }
}

// This short-lived reader joins only a unique system-retrieved ATVV peripheral.
// It performs a strict Device Information identity check and one Battery Level
// read. It never scans, pairs, opens audio, subscribes to notifications, or
// explicitly disconnects the peripheral.
private final class ConnectedBatteryRead: NSObject, CBCentralManagerDelegate, CBPeripheralDelegate, @unchecked Sendable {
    let handle: UInt64
    private let context: UInt64
    private let callback: MiMacATVVEventCallback
    private let queue: DispatchQueue
    // Delegate events, timeout and cancellation are serialized on this queue.
    private var active = true
    private var central: CBCentralManager?
    private var peripheral: CBPeripheral?
    private var identityCharacteristics: [CBUUID: CBCharacteristic] = [:]
    private var identityValues: [CBUUID: Data] = [:]
    private var batteryCharacteristic: CBCharacteristic?
    private var identityReadStarted = false
    private var identityValidated = false
    private var batteryReadStarted = false
    private var selectionAttempted = false
    private var timeout: DispatchWorkItem?

    init(handle: UInt64, context: UInt64, callback: MiMacATVVEventCallback) {
        self.handle = handle
        self.context = context
        self.callback = callback
        self.queue = DispatchQueue(label: "dev.mimac.atvv.battery.\(handle)", qos: .utility)
        super.init()
    }

    func start() {
        queue.async { [self] in
            guard active else { return }
            let timeout = DispatchWorkItem { [weak self] in self?.finishUnavailable() }
            self.timeout = timeout
            queue.asyncAfter(deadline: .now() + 8, execute: timeout)
            // Never create a Bluetooth permission prompt from the settings UI.
            guard CBManager.authorization == .allowedAlways else {
                finishUnavailable()
                return
            }
            central = CBCentralManager(
                delegate: self,
                queue: queue,
                options: [CBCentralManagerOptionShowPowerAlertKey: false]
            )
        }
    }

    func deliverValue(_ percent: Int) {
        guard (0...100).contains(percent) else {
            finishUnavailable()
            return
        }
        guard markFinished() else { return }
        let byte = UInt8(percent)
        withUnsafePointer(to: byte) { pointer in
            callback(context, BatteryReadEvent.value.rawValue, BatteryReadStatus.finalValue, pointer, 1)
        }
        BatteryReadRegistry.shared.remove(handle, matching: self)
        cleanup()
    }

    func finishUnavailable() {
        guard markFinished() else { return }
        callback(context, BatteryReadEvent.unavailable.rawValue, BatteryReadStatus.unavailable, nil, 0)
        BatteryReadRegistry.shared.remove(handle, matching: self)
        cleanup()
    }

    func cancel() {
        queue.async { [self] in
            if markFinished() { cleanup() }
        }
    }

    private func markFinished() -> Bool {
        guard active else { return false }
        active = false
        timeout?.cancel()
        timeout = nil
        return true
    }

    private func cleanup() {
        if peripheral?.delegate === self { peripheral?.delegate = nil }
        if central?.delegate === self { central?.delegate = nil }
        peripheral = nil
        central = nil
    }

    func centralManagerDidUpdateState(_ central: CBCentralManager) {
        guard self.central === central, active else { return }
        guard central.state == .poweredOn else {
            if central.state != .unknown && central.state != .resetting {
                finishUnavailable()
            }
            return
        }
        guard !selectionAttempted else { return }
        selectionAttempted = true
        // retrieveConnectedPeripherals is a system cache lookup, not a scan.
        let candidates = central.retrieveConnectedPeripherals(withServices: [atvvServiceUUID])
        guard candidates.count == 1, let candidate = candidates.first, candidate.delegate == nil,
              candidate.state == .connected || candidate.state == .disconnected else {
            finishUnavailable()
            return
        }
        peripheral = candidate
        candidate.delegate = self
        if candidate.state == .connected {
            candidate.discoverServices([deviceInformationServiceUUID, batteryServiceUUID])
        } else {
            // A retrieved system-connected device can appear disconnected to a
            // newly-created manager. Joining this known peripheral is not scan or pairing.
            central.connect(candidate, options: nil)
        }
    }

    func centralManager(_ central: CBCentralManager, didConnect peripheral: CBPeripheral) {
        guard self.central === central, accepts(peripheral) else { return }
        peripheral.discoverServices([deviceInformationServiceUUID, batteryServiceUUID])
    }

    func centralManager(_ central: CBCentralManager, didFailToConnect peripheral: CBPeripheral, error: Error?) {
        guard self.central === central, self.peripheral === peripheral else { return }
        finishUnavailable()
    }

    func centralManager(_ central: CBCentralManager, didDisconnectPeripheral peripheral: CBPeripheral, error: Error?) {
        guard self.central === central, self.peripheral === peripheral else { return }
        finishUnavailable()
    }

    func peripheral(_ peripheral: CBPeripheral, didDiscoverServices error: Error?) {
        guard accepts(peripheral), error == nil, let services = peripheral.services else {
            finishUnavailable()
            return
        }
        let infoServices = services.filter { $0.uuid == deviceInformationServiceUUID }
        let batteryServices = services.filter { $0.uuid == batteryServiceUUID }
        guard infoServices.count == 1, batteryServices.count == 1,
              let info = infoServices.first, let battery = batteryServices.first else {
            finishUnavailable()
            return
        }
        peripheral.discoverCharacteristics([modelNumberUUID, pnpIDUUID], for: info)
        peripheral.discoverCharacteristics([batteryLevelUUID], for: battery)
    }

    func peripheral(_ peripheral: CBPeripheral, didDiscoverCharacteristicsFor service: CBService, error: Error?) {
        guard accepts(peripheral), error == nil else {
            finishUnavailable()
            return
        }
        if service.uuid == deviceInformationServiceUUID {
            for characteristic in service.characteristics ?? [] where
                characteristic.uuid == modelNumberUUID || characteristic.uuid == pnpIDUUID {
                identityCharacteristics[characteristic.uuid] = characteristic
            }
            guard identityCharacteristics.count == 2,
                  let model = identityCharacteristics[modelNumberUUID],
                  let pnpID = identityCharacteristics[pnpIDUUID],
                  [model, pnpID].allSatisfy({ $0.properties.contains(.read) }) else {
                finishUnavailable()
                return
            }
            guard !identityReadStarted else { return }
            identityReadStarted = true
            peripheral.readValue(for: model)
            peripheral.readValue(for: pnpID)
            return
        }
        guard service.uuid == batteryServiceUUID else { return }
        let batteryCharacteristics = (service.characteristics ?? []).filter { $0.uuid == batteryLevelUUID }
        guard batteryCharacteristics.count == 1, let characteristic = batteryCharacteristics.first,
              characteristic.properties.contains(.read) else {
            finishUnavailable()
            return
        }
        batteryCharacteristic = characteristic
        maybeReadBattery(peripheral)
    }

    func peripheral(_ peripheral: CBPeripheral, didUpdateValueFor characteristic: CBCharacteristic, error: Error?) {
        guard accepts(peripheral) else { return }
        guard error == nil, let data = characteristic.value else {
            finishUnavailable()
            return
        }
        if characteristic === batteryCharacteristic {
            guard identityValidated, data.count == 1, data[0] <= 100 else {
                finishUnavailable()
                return
            }
            deliverValue(Int(data[0]))
            return
        }
        guard identityCharacteristics[characteristic.uuid] === characteristic else { return }
        identityValues[characteristic.uuid] = data
        guard identityValues.count == 2 else { return }
        let pnp = identityValues[pnpIDUUID] ?? Data()
        // Match source, vendor and product; ignore the final two version bytes.
        guard identityValues[modelNumberUUID].flatMap({ String(data: $0, encoding: .utf8) }) == "RC003",
              pnp.count == 7, pnp.prefix(5) == Data([0x01, 0x17, 0x27, 0xB8, 0x32]) else {
            finishUnavailable()
            return
        }
        identityValidated = true
        maybeReadBattery(peripheral)
    }

    private func maybeReadBattery(_ peripheral: CBPeripheral) {
        guard identityValidated, !batteryReadStarted, let characteristic = batteryCharacteristic else { return }
        batteryReadStarted = true
        peripheral.readValue(for: characteristic)
    }

    private func accepts(_ peripheral: CBPeripheral) -> Bool {
        active && self.peripheral === peripheral && peripheral.state == .connected
    }
}

@_cdecl("MiMacATVVTransportReadConnectedBattery")
public func MiMacATVVTransportReadConnectedBattery(_ context: UInt64, _ callback: MiMacATVVEventCallback?) -> UInt64 {
    guard let callback else { return 0 }
    return BatteryReadRegistry.shared.start(context: context, callback: callback)
}

@_cdecl("MiMacATVVTransportCancelBatteryRead")
public func MiMacATVVTransportCancelBatteryRead(_ handle: UInt64) -> Int32 {
    BatteryReadRegistry.shared.cancel(handle)
}
