// Minimal standard-C JNI stub header for local unit testing of besu/stateful/host.c
// without requiring a full JDK installation on the test host.
#ifndef BESU_MOCK_JNI_H
#define BESU_MOCK_JNI_H

#include <stdarg.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#define JNIEXPORT
#define JNICALL
#define JNI_ABORT 2

typedef int8_t jbyte;
typedef int32_t jint;
typedef int64_t jlong;
typedef uint8_t jboolean;
typedef jint jsize;

typedef void *jobject;
typedef void *jclass;
typedef void *jthrowable;
typedef void *jbyteArray;
typedef void *jlongArray;
typedef struct mock_jmethodID *jmethodID;

typedef union jvalue {
    jboolean z;
    jbyte b;
    jint i;
    jlong j;
    jobject l;
} jvalue;

struct JNINativeInterface_;
typedef const struct JNINativeInterface_ *JNIEnv;

struct JNINativeInterface_ {
    jclass (*GetObjectClass)(JNIEnv *, jobject);
    jmethodID (*GetMethodID)(JNIEnv *, jclass, const char *, const char *);
    jclass (*FindClass)(JNIEnv *, const char *);
    jobject (*NewGlobalRef)(JNIEnv *, jobject);
    void (*DeleteLocalRef)(JNIEnv *, jobject);
    jboolean (*ExceptionCheck)(JNIEnv *);
    jthrowable (*ExceptionOccurred)(JNIEnv *);
    void (*ExceptionClear)(JNIEnv *);
    jint (*Throw)(JNIEnv *, jthrowable);
    jint (*ThrowNew)(JNIEnv *, jclass, const char *);
    jbyteArray (*NewByteArray)(JNIEnv *, jsize);
    void (*SetByteArrayRegion)(JNIEnv *, jbyteArray, jsize, jsize, const jbyte *);
    void (*GetByteArrayRegion)(JNIEnv *, jbyteArray, jsize, jsize, jbyte *);
    jbyte *(*GetByteArrayElements)(JNIEnv *, jbyteArray, jboolean *);
    void (*ReleaseByteArrayElements)(JNIEnv *, jbyteArray, jbyte *, jint);
    jsize (*GetArrayLength)(JNIEnv *, jobject);
    jlongArray (*NewLongArray)(JNIEnv *, jsize);
    void (*SetLongArrayRegion)(JNIEnv *, jlongArray, jsize, jsize, const jlong *);
    void *(*GetDirectBufferAddress)(JNIEnv *, jobject);
    jlong (*GetDirectBufferCapacity)(JNIEnv *, jobject);
    jlong (*CallLongMethod)(JNIEnv *, jobject, jmethodID, ...);
    jlong (*CallLongMethodA)(JNIEnv *, jobject, jmethodID, const jvalue *);
    void (*CallVoidMethod)(JNIEnv *, jobject, jmethodID, ...);
    jobject (*CallObjectMethod)(JNIEnv *, jobject, jmethodID, ...);
};

#endif
