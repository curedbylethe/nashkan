#include <arpa/inet.h>
#include <ctype.h>
#include <curl/curl.h>
#include <errno.h>
#include <net/if.h>
#include <netinet/in.h>
#include <stdbool.h>
#include <stdio.h>
#include <string.h>
#include <sys/socket.h>

struct scope {
    unsigned int interface;
    int family;
    int error;
};

struct response {
    char body[128];
    size_t length;
};

static int bind_interface(void *context, curl_socket_t socket, curlsocktype purpose)
{
    struct scope *scope = context;
    int level = scope->family == AF_INET ? IPPROTO_IP : IPPROTO_IPV6;
    int option = scope->family == AF_INET ? IP_BOUND_IF : IPV6_BOUND_IF;

    if (purpose != CURLSOCKTYPE_IPCXN) {
        scope->error = EINVAL;
        return CURL_SOCKOPT_ERROR;
    }
    if (setsockopt(socket, level, option, &scope->interface, sizeof(scope->interface)) == -1) {
        scope->error = errno;
        return CURL_SOCKOPT_ERROR;
    }
    return CURL_SOCKOPT_OK;
}

static size_t read_body(char *data, size_t size, size_t count, void *context)
{
    struct response *response = context;
    if (size == 0 || count > (sizeof(response->body) - 1 - response->length) / size)
        return 0;

    size_t length = size * count;
    memcpy(response->body + response->length, data, length);
    response->length += length;
    response->body[response->length] = '\0';
    return length;
}

static bool source_ip(struct response *response, char *source)
{
    size_t start = 0;
    while (start < response->length && isspace((unsigned char)response->body[start]))
        start++;
    while (response->length > start && isspace((unsigned char)response->body[response->length - 1]))
        response->length--;
    response->body[response->length] = '\0';

    const char *body = response->body + start;
    if (strlen(body) != response->length - start)
        return false;

    struct in_addr ipv4;
    struct in6_addr ipv6;
    if (inet_pton(AF_INET, body, &ipv4) == 1)
        return inet_ntop(AF_INET, &ipv4, source, INET6_ADDRSTRLEN) != NULL;
    if (inet_pton(AF_INET6, body, &ipv6) == 1)
        return inet_ntop(AF_INET6, &ipv6, source, INET6_ADDRSTRLEN) != NULL;
    return false;
}

static bool probe(CURLU *url, struct curl_slist *resolve, struct scope *scope,
                  char *source)
{
    bool ipv4 = scope->family == AF_INET;
    const char *family = ipv4 ? "IPv4" : "IPv6";
    const char *mode = scope->interface ? "bound" : "ordinary";
    struct response response = {0};
    char error[CURL_ERROR_SIZE] = {0};
    CURL *request = curl_easy_init();
    bool success = false;

    if (!request ||
        curl_easy_setopt(request, CURLOPT_CURLU, url) != CURLE_OK ||
        curl_easy_setopt(request, CURLOPT_RESOLVE, resolve) != CURLE_OK ||
        curl_easy_setopt(request, CURLOPT_IPRESOLVE, ipv4 ? CURL_IPRESOLVE_V4 : CURL_IPRESOLVE_V6) != CURLE_OK ||
        curl_easy_setopt(request, CURLOPT_PROXY, "") != CURLE_OK ||
        curl_easy_setopt(request, CURLOPT_ERRORBUFFER, error) != CURLE_OK ||
        curl_easy_setopt(request, CURLOPT_CONNECTTIMEOUT, 5L) != CURLE_OK ||
        curl_easy_setopt(request, CURLOPT_TIMEOUT, 10L) != CURLE_OK ||
        curl_easy_setopt(request, CURLOPT_WRITEFUNCTION, read_body) != CURLE_OK ||
        curl_easy_setopt(request, CURLOPT_WRITEDATA, &response) != CURLE_OK) {
        fprintf(stderr, "%s %s: could not configure HTTPS request\n", family, mode);
        goto done;
    }
    if (scope->interface &&
        (curl_easy_setopt(request, CURLOPT_SOCKOPTDATA, scope) != CURLE_OK ||
         curl_easy_setopt(request, CURLOPT_SOCKOPTFUNCTION, bind_interface) != CURLE_OK)) {
        fprintf(stderr, "%s %s: could not configure interface binding\n", family, mode);
        goto done;
    }

    CURLcode result = curl_easy_perform(request);
    if (scope->error) {
        fprintf(stderr, "%s %s: interface binding failed: %s\n", family, mode, strerror(scope->error));
        goto done;
    }
    if (result != CURLE_OK) {
        fprintf(stderr, "%s %s: HTTPS request failed: %s\n", family, mode,
                error[0] ? error : curl_easy_strerror(result));
        goto done;
    }

    long status = 0;
    curl_easy_getinfo(request, CURLINFO_RESPONSE_CODE, &status);
    if (status != 200 || !source_ip(&response, source)) {
        fprintf(stderr, "%s %s: expected HTTP 200 with a plain IP address (got HTTP %ld)\n",
                family, mode, status);
        goto done;
    }

    printf("%s %s observed source: %s\n", family, mode, source);
    char *local = NULL;
    curl_easy_getinfo(request, CURLINFO_LOCAL_IP, &local);
    if (local && *local)
        printf("%s %s local address: %s\n", family, mode, local);
    success = true;

done:
    curl_easy_cleanup(request);
    return success;
}

static bool compare(CURLU *url, const char *host, const char *port, const char *address,
                    int family, unsigned int interface)
{
    const char *version = family == AF_INET ? "IPv4" : "IPv6";
    if (strcmp(address, "-") == 0) {
        printf("%s skipped: no destination supplied\n", version);
        return true;
    }

    char destination[512];
    int length = snprintf(destination, sizeof(destination),
                          family == AF_INET ? "%s:%s:%s" : "%s:%s:[%s]", host, port, address);
    if (length < 0 || (size_t)length >= sizeof(destination)) {
        fprintf(stderr, "%s: destination is too long\n", version);
        return false;
    }
    struct curl_slist *resolve = curl_slist_append(NULL, destination);
    if (!resolve) {
        fprintf(stderr, "%s: could not pin the HTTPS destination\n", version);
        return false;
    }

    char ordinary[INET6_ADDRSTRLEN];
    char bound[INET6_ADDRSTRLEN];
    struct scope scope = { .family = family };
    printf("%s destination: %s\n", version, address);
    bool baseline = probe(url, resolve, &scope, ordinary);
    scope.interface = interface;
    bool scoped = probe(url, resolve, &scope, bound);
    curl_slist_free_all(resolve);

    if (!scoped) {
        fprintf(stderr, "%s: scoped HTTPS path unavailable for this probe\n", version);
    } else if (!baseline) {
        fprintf(stderr, "%s: ordinary request failed, comparison unavailable\n", version);
    } else if (strcmp(ordinary, bound) == 0) {
        printf("%s: observed sources match; a distinct direct path was not established\n", version);
    } else {
        printf("%s: observed sources differ; compare them with known ISP and VPN egress\n", version);
    }
    return baseline && scoped;
}

static void usage(FILE *output, const char *program)
{
    fprintf(output, "Usage: %s INTERFACE HTTPS_URL IPV4|- IPV6|-\n", program);
}

int main(int argc, char **argv)
{
    if (argc == 2 && strcmp(argv[1], "--help") == 0) {
        usage(stdout, argv[0]);
        return 0;
    }
    if (argc != 5 || (strcmp(argv[3], "-") == 0 && strcmp(argv[4], "-") == 0)) {
        usage(stderr, argv[0]);
        return 2;
    }

    unsigned int interface = if_nametoindex(argv[1]);
    if (!interface) {
        fprintf(stderr, "Unknown interface: %s\n", argv[1]);
        return 2;
    }
    struct in6_addr address;
    if ((strcmp(argv[3], "-") != 0 && inet_pton(AF_INET, argv[3], &address) != 1) ||
        (strcmp(argv[4], "-") != 0 && inet_pton(AF_INET6, argv[4], &address) != 1)) {
        fprintf(stderr, "Expected numeric IPv4 and IPv6 destinations, or '-' for a skipped family\n");
        return 2;
    }

    if (curl_global_init(CURL_GLOBAL_DEFAULT) != CURLE_OK) {
        fprintf(stderr, "Could not initialize libcurl\n");
        return 1;
    }
    CURLU *url = curl_url();
    char *scheme = NULL;
    char *host = NULL;
    char *port = NULL;
    int result = 2;
    if (!url || curl_url_set(url, CURLUPART_URL, argv[2], CURLU_DISALLOW_USER) != CURLUE_OK ||
        curl_url_get(url, CURLUPART_SCHEME, &scheme, 0) != CURLUE_OK || strcmp(scheme, "https") != 0 ||
        curl_url_get(url, CURLUPART_HOST, &host, 0) != CURLUE_OK ||
        host[strspn(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-")] ||
        inet_pton(AF_INET, host, &address) == 1 ||
        curl_url_get(url, CURLUPART_PORT, &port, CURLU_DEFAULT_PORT) != CURLUE_OK) {
        fprintf(stderr, "Expected an HTTPS URL with a DNS hostname and no credentials\n");
    } else {
        printf("Interface: %s\n", argv[1]);
        bool ipv4 = compare(url, host, port, argv[3], AF_INET, interface);
        bool ipv6 = compare(url, host, port, argv[4], AF_INET6, interface);
        result = ipv4 && ipv6 ? 0 : 1;
    }

    curl_free(port);
    curl_free(host);
    curl_free(scheme);
    curl_url_cleanup(url);
    curl_global_cleanup();
    return result;
}
