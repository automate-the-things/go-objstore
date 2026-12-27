/*
 * test_objstore.c - Test program demonstrating go-objstore C API usage
 *
 * This program demonstrates:
 * 1. Creating a local storage backend
 * 2. Putting data into storage
 * 3. Getting data from storage
 * 4. Deleting data from storage
 * 5. Checking whether an object exists
 * 6. Listing objects page by page
 * 7. Storing, reading and replacing metadata
 * 8. Archiving an object to a second storage
 * 9. Proper error handling
 * 10. Resource cleanup
 */

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>
#include "libobjstore.h"

/* ANSI color codes for pretty output */
#define COLOR_GREEN "\x1b[32m"
#define COLOR_RED "\x1b[31m"
#define COLOR_YELLOW "\x1b[33m"
#define COLOR_BLUE "\x1b[34m"
#define COLOR_RESET "\x1b[0m"

/* Helper macros for printing test results */
#define PRINT_TEST(name) printf(COLOR_BLUE "[TEST] %s" COLOR_RESET "\n", name)
#define PRINT_PASS(msg) printf(COLOR_GREEN "[PASS] %s" COLOR_RESET "\n", msg)
#define PRINT_FAIL(msg) printf(COLOR_RED "[FAIL] %s" COLOR_RESET "\n", msg)
#define PRINT_INFO(msg) printf(COLOR_YELLOW "[INFO] %s" COLOR_RESET "\n", msg)

/* Helper function to print last error from objstore */
static void print_objstore_error(const char *context) {
    char *err = ObjstoreGetLastError();
    if (err) {
        PRINT_FAIL(context);
        printf("       Error: %s\n", err);
        ObjstoreFreeString(err);
    } else {
        PRINT_FAIL(context);
        printf("       Error: Unknown error (no error message available)\n");
    }
}

/* Helper function to create temporary directory for testing */
static int create_temp_dir(const char *path) {
    struct stat st = {0};

    if (stat(path, &st) == -1) {
        if (mkdir(path, 0755) != 0) {
            return -1;
        }
    }
    return 0;
}

/* Helper function to cleanup test directory */
static void cleanup_temp_dir(const char *path) {
    char cmd[256];
    snprintf(cmd, sizeof(cmd), "rm -rf %s", path);
    system(cmd);
}

/* Test 1: Version check */
static int test_version(void) {
    PRINT_TEST("Version Check");

    char *version = ObjstoreVersion();
    if (version == NULL) {
        PRINT_FAIL("Failed to get version");
        return -1;
    }

    printf("       Version: %s\n", version);
    ObjstoreFreeString(version);
    PRINT_PASS("Version check successful");
    return 0;
}

/* Test 2: Create local storage backend */
static int test_create_storage(int *handle_out) {
    PRINT_TEST("Create Local Storage Backend");

    const char *temp_dir = "/tmp/objstore_test";

    /* Create temporary directory */
    if (create_temp_dir(temp_dir) != 0) {
        PRINT_FAIL("Failed to create temporary directory");
        return -1;
    }

    /* Configure local storage */
    char *keys[] = {"path"};
    char *values[] = {(char *)temp_dir};

    int handle = ObjstoreNewStorage("local", keys, values, 1);
    if (handle < 0) {
        print_objstore_error("Failed to create storage backend");
        cleanup_temp_dir(temp_dir);
        return -1;
    }

    printf("       Storage handle: %d\n", handle);
    printf("       Base path: %s\n", temp_dir);
    *handle_out = handle;

    PRINT_PASS("Storage backend created successfully");
    return 0;
}

/* Test 3: Put operation */
static int test_put_operation(int handle) {
    PRINT_TEST("Put Operation");

    const char *key = "test/file1.txt";
    const char *data = "Hello, World! This is test data from C.";
    int data_len = strlen(data);

    int result = ObjstorePut(handle, (char *)key, (char *)data, data_len);
    if (result != 0) {
        print_objstore_error("Failed to put data");
        return -1;
    }

    printf("       Key: %s\n", key);
    printf("       Data length: %d bytes\n", data_len);
    PRINT_PASS("Put operation successful");
    return 0;
}

/* Test 4: Get operation */
static int test_get_operation(int handle) {
    PRINT_TEST("Get Operation");

    const char *key = "test/file1.txt";
    const char *expected_data = "Hello, World! This is test data from C.";
    char buffer[1024];

    memset(buffer, 0, sizeof(buffer));

    int bytes_read = ObjstoreGet(handle, (char *)key, buffer, sizeof(buffer));
    if (bytes_read < 0) {
        print_objstore_error("Failed to get data");
        return -1;
    }

    printf("       Key: %s\n", key);
    printf("       Bytes read: %d\n", bytes_read);
    printf("       Data: %s\n", buffer);

    /* Verify data matches */
    if (strcmp(buffer, expected_data) != 0) {
        PRINT_FAIL("Data mismatch");
        printf("       Expected: %s\n", expected_data);
        printf("       Got: %s\n", buffer);
        return -1;
    }

    PRINT_PASS("Get operation successful");
    return 0;
}

/* Test 5: Put multiple objects */
static int test_multiple_puts(int handle) {
    PRINT_TEST("Multiple Put Operations");

    const char *keys[] = {
        "data/file2.txt",
        "data/file3.txt",
        "documents/file4.txt"
    };
    const char *data[] = {
        "Content for file 2",
        "Content for file 3",
        "Content for file 4"
    };
    int num_files = 3;

    for (int i = 0; i < num_files; i++) {
        int result = ObjstorePut(handle, (char *)keys[i], (char *)data[i], strlen(data[i]));
        if (result != 0) {
            printf("       Failed on file %d: %s\n", i + 1, keys[i]);
            print_objstore_error("Put operation failed");
            return -1;
        }
        printf("       Stored: %s\n", keys[i]);
    }

    PRINT_PASS("Multiple put operations successful");
    return 0;
}

/* Test 6: Delete operation */
static int test_delete_operation(int handle) {
    PRINT_TEST("Delete Operation");

    const char *key = "test/file1.txt";

    /* First verify file exists */
    char buffer[256];
    int bytes_read = ObjstoreGet(handle, (char *)key, buffer, sizeof(buffer));
    if (bytes_read < 0) {
        print_objstore_error("File does not exist before delete");
        return -1;
    }
    printf("       File exists (size: %d bytes)\n", bytes_read);

    /* Delete the file */
    int result = ObjstoreDelete(handle, (char *)key);
    if (result != 0) {
        print_objstore_error("Failed to delete file");
        return -1;
    }
    printf("       Key deleted: %s\n", key);

    /* Verify file no longer exists */
    bytes_read = ObjstoreGet(handle, (char *)key, buffer, sizeof(buffer));
    if (bytes_read >= 0) {
        PRINT_FAIL("File still exists after delete");
        return -1;
    }
    printf("       Verified: file no longer accessible\n");

    PRINT_PASS("Delete operation successful");
    return 0;
}

/* Test 7: Error handling - invalid handle */
static int test_error_handling_invalid_handle(void) {
    PRINT_TEST("Error Handling - Invalid Handle");

    const char *key = "test/nonexistent.txt";
    const char *data = "test data";

    /* Use an invalid handle */
    int result = ObjstorePut(999999, (char *)key, (char *)data, strlen(data));
    if (result == 0) {
        PRINT_FAIL("Put with invalid handle should have failed");
        return -1;
    }

    /* Check error message */
    char *err = ObjstoreGetLastError();
    if (err == NULL) {
        PRINT_FAIL("Expected error message but got none");
        return -1;
    }

    printf("       Expected error received: %s\n", err);
    ObjstoreFreeString(err);

    PRINT_PASS("Error handling works correctly");
    return 0;
}

/* Test 8: Error handling - buffer too small */
static int test_error_handling_small_buffer(int handle) {
    PRINT_TEST("Error Handling - Buffer Too Small");

    const char *key = "data/file2.txt";
    char small_buffer[5];  /* Too small for the data */

    int result = ObjstoreGet(handle, (char *)key, small_buffer, sizeof(small_buffer));
    if (result >= 0) {
        PRINT_FAIL("Get with small buffer should have failed");
        return -1;
    }

    /* Check error message */
    char *err = ObjstoreGetLastError();
    if (err == NULL) {
        PRINT_FAIL("Expected error message but got none");
        return -1;
    }

    printf("       Expected error received: %s\n", err);
    ObjstoreFreeString(err);

    PRINT_PASS("Buffer size error handling works correctly");
    return 0;
}

/*
 * Test 9: Error handling - negative lengths
 *
 * Every length in this API crosses as a signed int, so a caller that
 * miscomputes one can hand us a negative value. Before these were validated,
 * ObjstorePut passed dataLen straight to C.GoBytes, which panics on a negative
 * length and aborts THIS process — the library's host — instead of returning
 * an error code the caller could act on.
 *
 * That is what makes this test worth its runtime: without the guards it does
 * not fail, it crashes the suite outright, and no later test reports at all.
 */
static int check_negative_length_error(const char *param) {
    char *err = ObjstoreGetLastError();
    if (err == NULL) {
        PRINT_FAIL("Expected an error message but got none");
        return -1;
    }
    /* The message must name the offending parameter: a caller holding only -1
     * and a string cannot otherwise tell which argument it got wrong. */
    if (strstr(err, param) == NULL) {
        printf("       Error did not name '%s': %s\n", param, err);
        ObjstoreFreeString(err);
        PRINT_FAIL("Error message must identify the offending parameter");
        return -1;
    }
    printf("       Expected error received: %s\n", err);
    ObjstoreFreeString(err);
    return 0;
}

static int test_negative_lengths(int handle) {
    PRINT_TEST("Error Handling - Negative Lengths");

    const char *key = "data/file2.txt";
    const char *data = "test data";
    char buffer[64];

    /* Put with a negative dataLen: this is the one that used to panic. */
    if (ObjstorePut(handle, (char *)key, (char *)data, -1) == 0) {
        PRINT_FAIL("Put with negative dataLen should have failed");
        return -1;
    }
    if (check_negative_length_error("dataLen") != 0) {
        return -1;
    }

    /* Get with a negative bufferSize. */
    if (ObjstoreGet(handle, (char *)key, buffer, -1) >= 0) {
        PRINT_FAIL("Get with negative bufferSize should have failed");
        return -1;
    }
    if (check_negative_length_error("bufferSize") != 0) {
        return -1;
    }

    /* NewStorage with a negative settingsCount, which used to be swallowed by
     * the `settingsCount > 0` guard and produce an empty settings map. */
    if (ObjstoreNewStorage((char *)"memory", NULL, NULL, -1) >= 0) {
        PRINT_FAIL("NewStorage with negative settingsCount should have failed");
        return -1;
    }
    if (check_negative_length_error("settingsCount") != 0) {
        return -1;
    }

    /* The guards must not have broken the valid path: a correct Put still
     * works after all of the above. Without this the suite would still pass if
     * the checks rejected everything. */
    if (ObjstorePut(handle, (char *)key, (char *)data, (int)strlen(data)) != 0) {
        print_objstore_error("Put with a valid length");
        PRINT_FAIL("Put with a valid length must still succeed");
        return -1;
    }

    PRINT_PASS("Negative lengths are rejected without aborting the process");
    return 0;
}

/* Test 10: Binary data handling */
static int test_binary_data(int handle) {
    PRINT_TEST("Binary Data Handling");

    const char *key = "binary/data.bin";
    unsigned char binary_data[256];
    unsigned char read_buffer[256];

    /* Create binary data with all byte values */
    for (int i = 0; i < 256; i++) {
        binary_data[i] = (unsigned char)i;
    }

    /* Store binary data */
    int result = ObjstorePut(handle, (char *)key, (char *)binary_data, 256);
    if (result != 0) {
        print_objstore_error("Failed to store binary data");
        return -1;
    }

    /* Retrieve binary data */
    int bytes_read = ObjstoreGet(handle, (char *)key, (char *)read_buffer, sizeof(read_buffer));
    if (bytes_read != 256) {
        PRINT_FAIL("Binary data size mismatch");
        printf("       Expected: 256 bytes, Got: %d bytes\n", bytes_read);
        return -1;
    }

    /* Verify data integrity */
    if (memcmp(binary_data, read_buffer, 256) != 0) {
        PRINT_FAIL("Binary data corruption detected");
        return -1;
    }

    printf("       Successfully stored and retrieved 256 bytes of binary data\n");
    PRINT_PASS("Binary data handling successful");
    return 0;
}

/* Helper for the tests below: a failed call must leave an error text. */
static int expect_error_text(const char *context) {
    char *err = ObjstoreGetLastError();
    if (err == NULL) {
        PRINT_FAIL(context);
        printf("       Expected an error text but got none\n");
        return -1;
    }
    printf("       Expected error received: %s\n", err);
    ObjstoreFreeString(err);
    return 0;
}

/* Test 11: Existence check */
static int test_exists(int handle) {
    PRINT_TEST("Existence Check");

    const char *key = "exists/present.txt";
    const char *data = "present";

    if (ObjstorePut(handle, (char *)key, (char *)data, (int)strlen(data)) != 0) {
        print_objstore_error("Failed to store the object to check");
        return -1;
    }

    if (ObjstoreExists(handle, (char *)key) != 1) {
        print_objstore_error("Exists must return 1 for a stored object");
        return -1;
    }

    /* A missing object is an answer, not a failure: no error is set. */
    if (ObjstoreExists(handle, (char *)"exists/missing.txt") != 0) {
        print_objstore_error("Exists must return 0 for a missing object");
        return -1;
    }
    char *err = ObjstoreGetLastError();
    if (err != NULL) {
        PRINT_FAIL("Exists must not set an error for a missing object");
        printf("       Error: %s\n", err);
        ObjstoreFreeString(err);
        return -1;
    }

    if (ObjstoreExists(999999, (char *)key) != -1) {
        PRINT_FAIL("Exists with an invalid handle must return -1");
        return -1;
    }
    if (expect_error_text("Exists with an invalid handle") != 0) {
        return -1;
    }

    PRINT_PASS("Existence check successful");
    return 0;
}

/* Test 12: Paged listing */
static int test_list_pages(int handle) {
    PRINT_TEST("Paged Listing");

    const char *keys[] = {"list/a.txt", "list/b.txt", "list/c.txt", "list/d.txt", "list/e.txt"};
    int seen[5] = {0};

    for (int i = 0; i < 5; i++) {
        if (ObjstorePut(handle, (char *)keys[i], (char *)"x", 1) != 0) {
            print_objstore_error("Failed to store an object to list");
            return -1;
        }
    }

    /* The first call passes NULL; each later call passes the token of the page
     * before it. The page limit stops a token that never ends. */
    char *token = NULL;
    int pages = 0;
    do {
        char *next = NULL;
        char *page = ObjstoreList(handle, (char *)"list/", NULL, token, 2, &next);
        if (token != NULL) {
            ObjstoreFreeString(token);
        }
        token = next;
        if (page == NULL) {
            print_objstore_error("Failed to list a page");
            return -1;
        }
        pages++;

        int on_page = 0;
        for (int i = 0; i < 5; i++) {
            char quoted[32];
            snprintf(quoted, sizeof(quoted), "\"%s\"", keys[i]);
            for (const char *at = strstr(page, quoted); at != NULL; at = strstr(at + 1, quoted)) {
                seen[i]++;
                on_page++;
            }
        }
        ObjstoreFreeString(page);
        if (on_page > 2) {
            PRINT_FAIL("A page holds more objects than maxResults");
            ObjstoreFreeString(token);
            return -1;
        }
    } while (token != NULL && pages < 10);

    if (token != NULL) {
        PRINT_FAIL("The listing did not end after ten pages");
        ObjstoreFreeString(token);
        return -1;
    }
    for (int i = 0; i < 5; i++) {
        if (seen[i] != 1) {
            PRINT_FAIL("Each key must be listed once");
            printf("       %s was listed %d times\n", keys[i], seen[i]);
            return -1;
        }
    }
    printf("       Listed 5 objects on %d pages\n", pages);

    /* A returned string is a failure of the test and is still freed. */
    char *page = ObjstoreList(handle, (char *)"list/", NULL, NULL, -1, &token);
    if (page != NULL) {
        PRINT_FAIL("List with a negative maxResults must return NULL");
        ObjstoreFreeString(page);
        ObjstoreFreeString(token);
        return -1;
    }
    if (check_negative_length_error("maxResults") != 0) {
        return -1;
    }

    page = ObjstoreList(handle, (char *)"list/", NULL, NULL, 2, NULL);
    if (page != NULL) {
        PRINT_FAIL("List without nextToken must return NULL");
        ObjstoreFreeString(page);
        return -1;
    }
    if (check_negative_length_error("nextToken") != 0) {
        return -1;
    }

    page = ObjstoreList(999999, (char *)"list/", NULL, NULL, 2, &token);
    if (page != NULL) {
        PRINT_FAIL("List with an invalid handle must return NULL");
        ObjstoreFreeString(page);
        ObjstoreFreeString(token);
        return -1;
    }
    if (expect_error_text("List with an invalid handle") != 0) {
        return -1;
    }

    PRINT_PASS("Paged listing successful");
    return 0;
}

/* Test 13: Metadata */
static int test_metadata(int handle) {
    PRINT_TEST("Metadata");

    const char *key = "metadata/report.txt";
    const char *missing = "metadata/missing.txt";
    const char *data = "report";
    char *custom_keys[] = {(char *)"author"};
    char *custom_values[] = {(char *)"c-client-test"};

    if (ObjstorePutWithMetadata(handle, (char *)key, (char *)data, (int)strlen(data),
                                (char *)"text/plain", NULL, custom_keys, custom_values, 1) != 0) {
        print_objstore_error("Failed to store an object with metadata");
        return -1;
    }

    char *metadata = ObjstoreGetMetadata(handle, (char *)key);
    if (metadata == NULL) {
        print_objstore_error("Failed to get metadata");
        return -1;
    }
    printf("       Stored: %s\n", metadata);
    int complete = strstr(metadata, "\"text/plain\"") != NULL &&
                   strstr(metadata, "\"author\"") != NULL &&
                   strstr(metadata, "\"c-client-test\"") != NULL;
    ObjstoreFreeString(metadata);
    if (!complete) {
        PRINT_FAIL("The content type or the custom entry is missing");
        return -1;
    }

    /* An update replaces all of it, so the custom entry must go. */
    if (ObjstoreUpdateMetadata(handle, (char *)key, (char *)"application/json", NULL, NULL, NULL, 0) != 0) {
        print_objstore_error("Failed to update metadata");
        return -1;
    }
    metadata = ObjstoreGetMetadata(handle, (char *)key);
    if (metadata == NULL) {
        print_objstore_error("Failed to get metadata after the update");
        return -1;
    }
    printf("       Updated: %s\n", metadata);
    int replaced = strstr(metadata, "\"application/json\"") != NULL &&
                   strstr(metadata, "text/plain") == NULL &&
                   strstr(metadata, "author") == NULL;
    ObjstoreFreeString(metadata);
    if (!replaced) {
        PRINT_FAIL("The update did not replace the old metadata");
        return -1;
    }

    metadata = ObjstoreGetMetadata(handle, (char *)missing);
    if (metadata != NULL) {
        PRINT_FAIL("GetMetadata of a missing key must return NULL");
        ObjstoreFreeString(metadata);
        return -1;
    }
    if (expect_error_text("GetMetadata of a missing key") != 0) {
        return -1;
    }
    if (ObjstoreUpdateMetadata(handle, (char *)missing, (char *)"text/plain", NULL, NULL, NULL, 0) != -1) {
        PRINT_FAIL("UpdateMetadata of a missing key must return -1");
        return -1;
    }
    if (expect_error_text("UpdateMetadata of a missing key") != 0) {
        return -1;
    }

    if (ObjstorePutWithMetadata(handle, (char *)key, (char *)data, (int)strlen(data),
                                NULL, NULL, custom_keys, custom_values, -1) != -1) {
        PRINT_FAIL("PutWithMetadata with a negative customCount must return -1");
        return -1;
    }
    if (check_negative_length_error("customCount") != 0) {
        return -1;
    }
    if (ObjstoreUpdateMetadata(handle, (char *)key, NULL, NULL, custom_keys, custom_values, -1) != -1) {
        PRINT_FAIL("UpdateMetadata with a negative customCount must return -1");
        return -1;
    }
    if (check_negative_length_error("customCount") != 0) {
        return -1;
    }

    PRINT_PASS("Metadata calls successful");
    return 0;
}

/* Test 14: Archive to a second local directory */
static int test_archive(int handle) {
    PRINT_TEST("Archive");

    const char *archive_dir = "/tmp/objstore_test_archive";
    const char *key = "archive/old.txt";
    const char *data = "archived data";
    char *settings_keys[] = {(char *)"path"};
    char *settings_values[] = {(char *)archive_dir};
    char buffer[64];
    int archive = -1;
    int result = -1;

    if (create_temp_dir(archive_dir) != 0) {
        PRINT_FAIL("Failed to create the archive directory");
        goto done;
    }
    if (ObjstorePut(handle, (char *)key, (char *)data, (int)strlen(data)) != 0) {
        print_objstore_error("Failed to store the object to archive");
        goto done;
    }
    if (ObjstoreArchive(handle, (char *)key, (char *)"local", settings_keys, settings_values, 1,
                        NULL, 0, NULL, 0) != 0) {
        print_objstore_error("Failed to archive the object");
        goto done;
    }

    /* Read the copy back through a storage of its own. */
    archive = ObjstoreNewStorage((char *)"local", settings_keys, settings_values, 1);
    if (archive < 0) {
        print_objstore_error("Failed to open the archive directory");
        goto done;
    }
    int bytes_read = ObjstoreGet(archive, (char *)key, buffer, sizeof(buffer));
    if (bytes_read < 0) {
        print_objstore_error("Failed to read the archived object");
        goto done;
    }
    if (bytes_read != (int)strlen(data) || memcmp(buffer, data, strlen(data)) != 0) {
        PRINT_FAIL("The archived object differs from the source");
        goto done;
    }
    if (ObjstoreExists(handle, (char *)key) != 1) {
        PRINT_FAIL("Archive must leave the source object in place");
        goto done;
    }

    if (ObjstoreArchive(handle, (char *)"archive/missing.txt", (char *)"local", settings_keys,
                        settings_values, 1, NULL, 0, NULL, 0) != -1) {
        PRINT_FAIL("Archive of a missing key must return -1");
        goto done;
    }
    if (expect_error_text("Archive of a missing key") != 0) {
        goto done;
    }
    if (ObjstoreArchive(handle, (char *)key, (char *)"no-such-type", settings_keys,
                        settings_values, 1, NULL, 0, NULL, 0) != -1) {
        PRINT_FAIL("Archive to an unknown destination type must return -1");
        goto done;
    }
    if (expect_error_text("Archive to an unknown destination type") != 0) {
        goto done;
    }

    PRINT_PASS("Archive successful");
    result = 0;

done:
    if (archive >= 0) {
        ObjstoreClose(archive);
    }
    cleanup_temp_dir("/tmp/objstore_test_archive");
    return result;
}

int main(void) {
    int handle = -1;
    int failed_tests = 0;

    printf("\n");
    printf("========================================\n");
    printf("  go-objstore C API Test Suite\n");
    printf("========================================\n");
    printf("\n");

    /* Run all tests */
    if (test_version() != 0) failed_tests++;
    printf("\n");

    if (test_create_storage(&handle) != 0) {
        failed_tests++;
        goto cleanup;
    }
    printf("\n");

    if (test_put_operation(handle) != 0) failed_tests++;
    printf("\n");

    if (test_get_operation(handle) != 0) failed_tests++;
    printf("\n");

    if (test_multiple_puts(handle) != 0) failed_tests++;
    printf("\n");

    if (test_delete_operation(handle) != 0) failed_tests++;
    printf("\n");

    if (test_error_handling_invalid_handle() != 0) failed_tests++;
    printf("\n");

    if (test_error_handling_small_buffer(handle) != 0) failed_tests++;
    printf("\n");

    if (test_negative_lengths(handle) != 0) failed_tests++;
    printf("\n");

    if (test_binary_data(handle) != 0) failed_tests++;
    printf("\n");

    if (test_exists(handle) != 0) failed_tests++;
    printf("\n");

    if (test_list_pages(handle) != 0) failed_tests++;
    printf("\n");

    if (test_metadata(handle) != 0) failed_tests++;
    printf("\n");

    if (test_archive(handle) != 0) failed_tests++;
    printf("\n");

cleanup:
    /* Cleanup */
    if (handle >= 0) {
        PRINT_INFO("Closing storage handle and cleaning up...");
        ObjstoreClose(handle);
        cleanup_temp_dir("/tmp/objstore_test");
    }

    /* Print summary */
    printf("\n");
    printf("========================================\n");
    if (failed_tests == 0) {
        printf(COLOR_GREEN "  ALL TESTS PASSED!" COLOR_RESET "\n");
    } else {
        printf(COLOR_RED "  %d TEST(S) FAILED" COLOR_RESET "\n", failed_tests);
    }
    printf("========================================\n");
    printf("\n");

    return failed_tests == 0 ? 0 : 1;
}
