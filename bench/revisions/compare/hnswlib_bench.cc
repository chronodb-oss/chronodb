// Measures hnswlib on one run exported by the revision benchmark. compare.py builds and calls it.
//
// hnswlib knows nothing about time, so this does what an application would have to: every revision
// is an element, and a filter function checks its validity interval and tenant during the search.
// "now, current only" instead searches an index that holds just the current revisions. It is the
// best case for questions about the present, and cannot answer any about the past.
//
// Prints one JSON object per line.
#include <algorithm>
#include <atomic>
#include <chrono>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <fstream>
#include <functional>
#include <numeric>
#include <random>
#include <sstream>
#include <string>
#include <thread>
#include <vector>

#include "hnswlib/hnswlib.h"

using Clock = std::chrono::steady_clock;
static double since(Clock::time_point t) { return std::chrono::duration<double>(Clock::now() - t).count(); }

template <typename T>
static std::vector<T> load(const std::string& path, size_t n) {
    std::vector<T> v(n);
    std::ifstream f(path, std::ios::binary);
    if (!f.read(reinterpret_cast<char*>(v.data()), std::streamsize(n * sizeof(T))) || f.peek() != EOF) {
        fprintf(stderr, "%s: wrong size\n", path.c_str());
        exit(1);
    }
    return v;
}

static void parallel(size_t n, int threads, const std::function<void(size_t)>& fn) {
    std::atomic<size_t> next{0};
    std::vector<std::thread> pool;
    for (int t = 0; t < threads; t++)
        pool.emplace_back([&] {
            for (size_t i; (i = next++) < n;) fn(i);
        });
    for (auto& t : pool) t.join();
}

struct Filter : hnswlib::BaseFilterFunctor {
    const std::vector<int64_t>&from, &to;
    const std::vector<int32_t>& tenant_of;
    int64_t at;
    int tenant;  // -1: any
    Filter(const std::vector<int64_t>& f, const std::vector<int64_t>& t, const std::vector<int32_t>& n, int64_t a, int w)
        : from(f), to(t), tenant_of(n), at(a), tenant(w) {}
    bool operator()(hnswlib::labeltype i) override {
        return from[i] <= at && at < to[i] && (tenant < 0 || tenant_of[i] == tenant);
    }
};

int main(int argc, char** argv) {
    if (argc != 14) {
        fprintf(stderr, "usage: %s dir revisions facts dims queries tenants k round_len now past past_round threads ef,ef\n", argv[0]);
        return 1;
    }
    const std::string dir = std::string(argv[1]) + "/";
    auto num = [&](int i) { return size_t(std::stoull(argv[i])); };
    const size_t revisions = num(2), facts = num(3), dims = num(4), nq = num(5), tenants = num(6), k = num(7);
    const int64_t round_len = int64_t(num(8)), now = int64_t(num(9)), past = int64_t(num(10));
    const size_t past_round = num(11);
    const int threads = int(num(12));
    std::vector<size_t> efs;
    std::stringstream list(argv[13]);
    for (std::string s; std::getline(list, s, ',');) efs.push_back(std::stoul(s));

    const size_t rows = revisions * facts;
    const auto vecs = load<float>(dir + "vectors.f32", rows * dims);
    const auto queries = load<float>(dir + "queries.f32", nq * dims);
    std::vector<int64_t> from(rows), to(rows);
    std::vector<int32_t> tenant_of(rows);
    for (size_t i = 0; i < rows; i++) {
        size_t round = i / facts;
        from[i] = int64_t(round + 1) * round_len;
        to[i] = round + 1 == revisions ? INT64_MAX : int64_t(round + 2) * round_len;
        tenant_of[i] = int32_t(i % facts % tenants);
    }

    hnswlib::InnerProductSpace space(dims);
    std::mt19937 rng(1);
    auto build = [&](hnswlib::HierarchicalNSW<float>& index, size_t first_round) {
        auto start = Clock::now();
        for (size_t round = first_round; round < revisions; round++) {
            std::vector<size_t> order(facts);
            std::iota(order.begin(), order.end(), round * facts);
            std::shuffle(order.begin(), order.end(), rng);
            parallel(facts, threads, [&](size_t i) { index.addPoint(&vecs[order[i] * dims], order[i]); });
        }
        return double((revisions - first_round) * facts) / since(start);
    };
    hnswlib::HierarchicalNSW<float> all(&space, rows, 16, 200);
    printf("{\"build\": \"all revisions\", \"inserts_per_sec\": %.0f}\n", build(all, 0));

    auto measure = [&](const char* name, hnswlib::HierarchicalNSW<float>& index, bool filtered, bool tagged,
                       size_t round, int64_t at, const char* truth_file) {
        const size_t live = tagged ? facts / tenants : facts, want = std::min(k, live);
        const auto truth = load<int32_t>(dir + truth_file, nq * want);
        auto search = [&](size_t q) {
            Filter f(from, to, tenant_of, at, tagged ? int(q % tenants) : -1);
            auto heap = index.searchKnn(&queries[q * dims], k, filtered ? &f : nullptr);
            std::vector<size_t> got;
            for (; !heap.empty(); heap.pop()) got.push_back(heap.top().second);
            return got;
        };
        for (size_t ef : efs) {
            index.setEf(ef);
            size_t found = 0, wrong = 0, brief = 0;
            for (size_t q = 0; q < nq; q++) {
                auto got = search(q);
                brief += got.size() < want;
                for (size_t i : got) {
                    auto t = truth.begin() + long(q * want);
                    if (i / facts != round || (tagged && i % facts % tenants != q % tenants))
                        wrong++;
                    else
                        found += std::find(t, t + long(want), int32_t(i % facts)) != t + long(want);
                }
            }
            std::vector<double> ms;
            for (int pass = 0; pass < 3; pass++)
                for (size_t q = 0; q < nq; q++) {
                    auto start = Clock::now();
                    search(q);
                    ms.push_back(since(start) * 1000);
                }
            std::sort(ms.begin(), ms.end());
            std::atomic<size_t> next{0}, done{0};
            auto start = Clock::now();
            parallel(size_t(threads), threads, [&](size_t) {
                while (since(start) < 2) search(next++ % nq), done++;
            });
            printf("{\"name\": \"%s\", \"ef_search\": %zu, \"live_facts\": %zu, \"recall_at_10\": %.4f, \"wrong_results\": %zu, "
                   "\"short_answers\": %zu, \"p50_ms\": %.4f, \"p99_ms\": %.4f, \"qps\": %.0f}\n",
                   name, ef, live, double(found) / double(nq * want), wrong, brief, ms[ms.size() / 2], ms[ms.size() * 99 / 100],
                   double(done) / since(start));
            fflush(stdout);
        }
    };
    const size_t last = revisions - 1;
    measure("now", all, true, false, last, now, "truth_now.i32");
    measure("now, one tenant", all, true, true, last, now, "truth_tenant.i32");
    if (revisions > 1) {
        measure("valid_at the past", all, true, false, past_round, past, "truth_past.i32");
        hnswlib::HierarchicalNSW<float> current(&space, facts, 16, 200);
        build(current, last);
        measure("now, current only", current, false, false, last, now, "truth_now.i32");
    }
}
