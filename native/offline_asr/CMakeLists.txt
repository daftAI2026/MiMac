cmake_minimum_required(VERSION 3.20)
project(mimac_offline_asr_worker LANGUAGES C CXX)

if(NOT DEFINED SHERPA_SOURCE_DIR OR NOT DEFINED SHERPA_LIBRARY_DIR OR NOT DEFINED WHISPER_SOURCE_DIR)
  message(FATAL_ERROR "Set SHERPA_SOURCE_DIR, SHERPA_LIBRARY_DIR, and WHISPER_SOURCE_DIR")
endif()

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(BUILD_SHARED_LIBS OFF CACHE BOOL "Build Whisper and ggml statically" FORCE)
set(WHISPER_BUILD_TESTS OFF CACHE BOOL "" FORCE)
set(WHISPER_BUILD_EXAMPLES OFF CACHE BOOL "" FORCE)
set(WHISPER_BUILD_SERVER OFF CACHE BOOL "" FORCE)
set(WHISPER_BUILD_BENCHMARKS OFF CACHE BOOL "" FORCE)
set(WHISPER_FFMPEG OFF CACHE BOOL "" FORCE)
set(WHISPER_CURL OFF CACHE BOOL "" FORCE)

add_subdirectory("${WHISPER_SOURCE_DIR}" whisper)

find_library(SHERPA_C_API_LIBRARY NAMES sherpa-onnx-c-api
  PATHS "${SHERPA_LIBRARY_DIR}" NO_DEFAULT_PATH REQUIRED)

add_executable(mimac-offline-asr-worker worker.cpp)
target_include_directories(mimac-offline-asr-worker PRIVATE "${SHERPA_SOURCE_DIR}")
target_link_libraries(mimac-offline-asr-worker PRIVATE whisper "${SHERPA_C_API_LIBRARY}")
target_compile_options(mimac-offline-asr-worker PRIVATE -Wall -Wextra -Wpedantic)
set_target_properties(mimac-offline-asr-worker PROPERTIES
  INSTALL_RPATH "@loader_path/lib"
  BUILD_WITH_INSTALL_RPATH ON
)
