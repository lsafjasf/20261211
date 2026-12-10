cmake_minimum_required(VERSION 3.16)
project(dictionary_bitmap LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

if(NOT CMAKE_BUILD_TYPE)
    set(CMAKE_BUILD_TYPE Release CACHE STRING "Build type" FORCE)
endif()

add_library(dictionary_core
    src/dictionary.cpp
    src/snapshot.cpp
)
target_include_directories(dictionary_core PUBLIC include)
target_compile_options(dictionary_core PRIVATE
    -Wall -Wextra -Wpedantic -Wconversion -Wshadow
)

add_executable(dictdb src/main.cpp)
target_link_libraries(dictdb PRIVATE dictionary_core)

enable_testing()
add_executable(dictionary_tests tests/test_dictionary.cpp)
target_link_libraries(dictionary_tests PRIVATE dictionary_core)
target_compile_options(dictionary_tests PRIVATE
    -Wall -Wextra -Wpedantic -Wconversion -Wshadow
)
add_test(NAME dictionary_tests COMMAND dictionary_tests)

add_executable(dictionary_bench bench/benchmark.cpp)
target_link_libraries(dictionary_bench PRIVATE dictionary_core)
target_compile_options(dictionary_bench PRIVATE
    -Wall -Wextra -Wpedantic -Wconversion -Wshadow
)
