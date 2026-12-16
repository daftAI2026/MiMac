import Testing
@testable import SiriGlassModel

struct AudioMetersInputTests {
    @Test(arguments: [Float(0), 1, 1.25, .greatestFiniteMagnitude, -0.01, .nan, .infinity, -.infinity])
    func acceptsExactlyFiniteNonnegativeMagnitudes(_ value: Float) {
        let input = AudioMetersInput(normalizedPowerAmplitudes: [value], stopFrequenciesHz: [200])
        #expect((input.validationError() == nil) == (value.isFinite && value >= 0))
    }

    @Test(arguments: [0, 1, 2, 63, 64, 65])
    func requiresOneToSixtyFourMatchedBins(_ count: Int) {
        let bins = (0..<count).map { Float($0 + 1) }
        for length in max(0, count - 1)...(count + 1) {
            let input = AudioMetersInput(normalizedPowerAmplitudes: .init(repeating: 1.25, count: length),
                                         stopFrequenciesHz: bins)
            #expect((input.validationError() == nil) == (length == count && (1...64).contains(count)))
        }
    }

    @Test(arguments: [Float(-1), 0, 1, 2, 3, 4, .nan, .infinity, -.infinity])
    func requiresStrictlyIncreasingFrequencies(_ value: Float) {
        for index in 0..<3 {
            var frequencies: [Float] = [1, 2, 3]
            frequencies[index] = value
            let input = AudioMetersInput(normalizedPowerAmplitudes: [1, 1, 1], stopFrequenciesHz: frequencies)
            let valid = value.isFinite && value > Float(index) && (index == 2 || value < Float(index + 2))
            #expect((input.validationError() == nil) == valid)
        }
    }
}
