cmake_minimum_required(VERSION 3.20)
project(blockcodec LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

add_library(blockcodec
    src/decoder.cpp
    src/container.cpp
    src/raw_block.cpp
)
target_include_directories(blockcodec PUBLIC include)
target_compile_options(blockcodec PRIVATE -Wall -Wextra -Wpedantic)

add_executable(blockdec src/main.cpp)
target_link_libraries(blockdec PRIVATE blockcodec)

include(CTest)
if(BUILD_TESTING)
    add_executable(blockcodec_tests tests/decoder_test.cpp)
    target_link_libraries(blockcodec_tests PRIVATE blockcodec)
    add_test(NAME blockcodec_tests COMMAND blockcodec_tests)
    add_test(NAME blockdec_cli
             COMMAND bash ${CMAKE_CURRENT_SOURCE_DIR}/tests/cli_test.sh
                          $<TARGET_FILE:blockdec>)
endif()

add_executable(blockcodec_bench bench/benchmark.cpp)
target_link_libraries(blockcodec_bench PRIVATE blockcodec)

